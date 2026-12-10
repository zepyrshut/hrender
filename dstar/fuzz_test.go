package dstar_test

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/zepyrshut/hrender"
	"github.com/zepyrshut/hrender/dstar"
)

// A value inside a JS string, once the browser decodes the attribute, must stay
// inside that string, whatever it holds.
func Fuzz_QuotedValue(f *testing.F) {
	for _, s := range []string{"O'Brien", `a"b`, "`${$x}`", `\`, "</b>", "a" + string(rune(0x2028)) + "b", "&#39;", "@get('/x')"} {
		f.Add(s)
	}
	pages := []struct{ page, prefix, quote string }{
		{`<b data-show="x == '{{ .V }}'"></b>`, `x == '`, `'`},
		{`<b data-text="&quot;{{ .V }}&quot;"></b>`, `"`, `"`},
		{"<b data-text=\"`{{ .V }}`\"></b>", "`", "`"},
		{`<b data-show='x == "{{ .V }}"'></b>`, `x == "`, `"`},
		{`<b data-on:click="x = '{{ .V }}'"></b>`, `x = '`, `'`},
		{"<b data-on:click=\"x = `{{ .V }}`\"></b>", "x = `", "`"},
		{`<b data-style="{c: '{{ .V }}'}"></b>`, `{c: '`, `'`},
		{`<b data-attr:src="$p || '{{ .V }}'"></b>`, `$p || '`, `'`},
	}
	f.Fuzz(func(t *testing.T, v string) {
		for _, p := range pages {
			out, err := render(dstar.Options{Strict: true}, p.page, hrender.H{"V": v})
			if err != nil {
				t.Fatalf("%s: %v", p.page, err)
			}
			attrQuote := out[strings.IndexByte(out, '=')+1]
			raw, ok := strings.CutSuffix(out[strings.IndexByte(out, '=')+2:], string(attrQuote)+"></b>")
			if !ok || strings.IndexByte(raw, attrQuote) >= 0 {
				t.Fatalf("%s: the attribute value closes early: %s", p.page, out)
			}
			content, ok := strings.CutPrefix(html.UnescapeString(raw), p.prefix)
			suffix := p.quote
			if p.prefix == `{c: '` {
				suffix = `'}`
			}
			if content, ok = strings.CutSuffix(content, suffix); !ok {
				t.Fatalf("%s: lost its frame: %s", p.page, out)
			}
			if !staysInString(content, p.quote[0]) {
				t.Fatalf("%s: %q escapes the JS string: %s", p.page, v, out)
			}
		}
	})
}

func staysInString(s string, quote byte) bool {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			if i++; i == len(s) {
				return false
			}
		// U+2028 and U+2029 are allowed in JS strings since ES2019.
		case s[i] == quote, s[i] == '\n', s[i] == '\r':
			return quote == '`' && s[i] != quote
		case quote == '`' && strings.HasPrefix(s[i:], "${"):
			return false
		}
	}
	return true
}

var ident = regexp.MustCompile(`^[A-Za-z0-9_.]*$`)

// Strict mode never lets a plain string through as code; warn mode never fails.
func Fuzz_StrictValue(f *testing.F) {
	for _, s := range []string{"0,92", "abc_1.2", "a b", "", "$x", "1); alert(1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		data := hrender.H{"V": v}
		if _, err := render(dstar.Options{Strict: true}, `<b data-show="{{ .V }}"></b>`, data); err == nil {
			t.Fatalf("plain string %q rendered as code", v)
		}
		for _, page := range []string{`<b data-show="$_x{{ .V }}"></b>`, `<b data-on:click="$_x{{ .V }} = 1"></b>`} {
			out, err := render(dstar.Options{Strict: true}, page, data)
			if (err == nil) != ident.MatchString(v) {
				t.Fatalf("%s with %q: got %q, %v", page, v, out, err)
			}
		}
		opts := dstar.Options{Report: func(string, error) {}}
		for _, page := range []string{`<b data-show="{{ .V }}"></b>`, `<b data-show="$_x{{ .V }}"></b>`} {
			if _, err := render(opts, page, data); err != nil {
				t.Fatalf("warn mode failed: %v", err)
			}
		}
	})
}

// Any template that loads without the plugin loads and renders with it.
func Fuzz_Template(f *testing.F) {
	for _, s := range []string{
		`<b data-show="$_{{ .K }}Open && '{{ .S }}' == {{ .N }}"></b>`,
		`<b data-on:click='@get("{{ printf "/a/%s" .S }}")' {{ if .B }}data-text="{{ .S }}"{{ end }}>`,
		"<b data-text=\"`${ {{ .N }} }`\" data-attr:{{ .K }}=\"{{ .S }}\"></b>",
		`<b data-signals="{a: {{ index .M "}}'" }}}" data-bind={{ .K }}>`,
		`<script>'</script><b data-show="'\{{ .S }}'"><!-- {{ .S }}`,
		`<b data-style="{c: '{{ .S }}'}" data-show="{{/* c */}}{{- .N -}}">`,
		`<p>{{/* the <script> below */}}</p><b data-show="$k == '{{ .S }}'">`,
	} {
		f.Add(s)
	}
	data := hrender.H{"K": "k", "S": "a'b", "N": 1, "B": true, "M": map[string]int{}}
	f.Fuzz(func(t *testing.T, page string) {
		fsys := fstest.MapFS{"p.html": {Data: []byte(page)}}
		plain := hrender.NewHTMLRender(fsys, true)
		if plain.Load() != nil {
			return
		}
		r := hrender.NewHTMLRender(fsys, true)
		p := dstar.New(dstar.Options{Report: func(string, error) {}, Routes: func(string, string) bool { return true }})
		r.Use(p)
		if err := r.Load(); err != nil {
			t.Fatalf("loads without the plugin, not with it: %v", err)
		}
		_, _ = r.RenderS("p", data)
		_ = p.UndeclaredSignals()
	})
}

// Datastar v1.0.5 splits a data-signals, data-text… expression into statements
// with this regexp before running it. It reads \" as an escaped quote even after
// another \, so "a\\" and a later ";" make two statements and a syntax error.
// Go's regexp picks alternatives as JS does.
var datastarStatements = regexp.MustCompile(`(?:/(?:\\/|[^/])*/|"(?:\\"|[^"])*"|'(?:\\'|[^'])*'|` +
	"`(?:\\\\`|[^`])*`" + `|\(\s*(?:(?:function)\s*\(\s*\)|(?:\(\s*\))\s*=>)\s*(?:\{[\s\S]*?\}|[^;){]*)\s*\)\s*\(\s*\)|[^;])+`)

// Two strings in one expression stay one statement for Datastar and keep their
// values, whatever they hold.
func Fuzz_OneStatement(f *testing.F) {
	f.Add(`pan\`, "a;b")
	f.Add(`\`, "")
	f.Add(`\`, `\";x=1;//`)
	f.Add("a'b\"", "`${$x}`;")
	type pair struct {
		A string `json:"a"`
		B string `json:"b"`
	}
	pages := []struct{ name, page string }{
		{"signals function", `<b data-signals="{{ signals .P }}"></b>`},
		{"JSON value", `<b data-signals="{{ .P }}"></b>`},
		{"quoted strings", `<b data-text="['{{ .P.A }}', '{{ .P.B }}']"></b>`},
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if !utf8.ValidString(a) || !utf8.ValidString(b) {
			return // JSON writes invalid UTF-8 as U+FFFD
		}
		want := pair{a, b}
		for _, p := range pages {
			out, err := render(dstar.Options{Strict: true}, p.page, hrender.H{"P": want})
			if err != nil {
				t.Fatalf("%s: %v", p.name, err)
			}
			raw, _ := strings.CutSuffix(out[strings.IndexByte(out, '"')+1:], `"></b>`)
			expr := html.UnescapeString(raw)
			if n := len(datastarStatements.FindAllString(expr, -1)); n != 1 {
				t.Fatalf("%s: Datastar splits %s into %d statements", p.name, expr, n)
			}
			var got pair
			if strings.HasPrefix(expr, "[") {
				var l []string
				err = json.Unmarshal([]byte(strings.ReplaceAll(expr, "'", `"`)), &l)
				if len(l) == 2 {
					got = pair{l[0], l[1]}
				}
			} else {
				err = json.Unmarshal([]byte(expr), &got)
			}
			if err != nil || got != want {
				t.Fatalf("%s: %s reads back as %q, %v; want %q", p.name, expr, got, err, want)
			}
		}
	})
}

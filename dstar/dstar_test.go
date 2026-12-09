package dstar_test

import (
	"errors"
	"html/template"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zepyrshut/hrender"
	"github.com/zepyrshut/hrender/dstar"
)

func render(opts dstar.Options, page string, data any) (string, error) {
	r := hrender.NewHTMLRender(fstest.MapFS{"pages/p.html": {Data: []byte(page)}}, true)
	r.Use(dstar.New(opts))
	return r.RenderS("pages/p", data)
}

type report struct{ sites, errs []string }

func (r *report) opts(strict bool) dstar.Options {
	return dstar.Options{Strict: strict, Report: func(site string, err error) {
		r.sites = append(r.sites, site)
		r.errs = append(r.errs, err.Error())
	}}
}

func Test_Escaping(t *testing.T) {
	tests := []struct {
		name, page string
		data       any
		want       string
	}{
		{"after a template comment", `<p>{{/* the <script> below */}}</p><b data-show="$k == '{{ .S }}'"></b>`, hrender.H{"S": "a' || alert(1) || '"}, `<p></p><b data-show="$k == 'a\u0027 || alert(1) || \u0027'"></b>`},
		{"quoted URL in a url attribute", `<b data-attr:src="$p || '{{ .U }}'"></b>`, hrender.H{"U": "/img?a=1&b=2"}, `<b data-attr:src="$p || '/img?a=1&amp;b=2'"></b>`},
		{"predefined escaper last", `<b data-init="@get('items?q={{ .Q | urlquery }}')"></b>`, hrender.H{"Q": "a&b c"}, `<b data-init="@get('items?q=a%26b&#43;c')"></b>`},
		{"number in value position", `<b data-show="$n > {{ .N }}"></b>`, hrender.H{"N": 3}, `<b data-show="$n > 3"></b>`},
		{"float and bool", `<b data-show="{{ .F }} && {{ .B }}"></b>`, hrender.H{"F": 0.92, "B": true}, `<b data-show="0.92 && true"></b>`},
		{"code as code", `<b data-show="{{ .C }}"></b>`, hrender.H{"C": template.JS("$a && !$b")}, `<b data-show="$a &amp;&amp; !$b"></b>`},
		{"map as JSON", `<b data-signals="{{ .M }}"></b>`, hrender.H{"M": map[string]any{"a": 1}}, `<b data-signals="{&#34;a&#34;:1}"></b>`},
		{"missing key as nothing", `<b data-text="{{ .Nope }}"></b>`, hrender.H{}, `<b data-text=""></b>`},
		{"signals function", `<b data-signals="{{ signals .F }}"></b>`, hrender.H{"F": struct {
			Name string `json:"name"`
		}{"O'Brien"}}, `<b data-signals="{&#34;name&#34;:&#34;O&#39;Brien&#34;}"></b>`},
		{"glued to a name", `<b data-show="$_sched{{ .I }}Open"></b>`, hrender.H{"I": 2}, `<b data-show="$_sched2Open"></b>`},
		{"glued in a signal key", `<b data-signals="{_{{ .K }}Open: false}"></b>`, hrender.H{"K": "menu"}, `<b data-signals="{_menuOpen: false}"></b>`},
		{"glued in data-on is code", `<b data-on:click="$_{{ .K }}Open = true"></b>`, hrender.H{"K": "menu"}, `<b data-on:click="$_menuOpen = true"></b>`},
		{"glued with modifiers", `<b data-on:input__debounce.500ms="$_{{ .K }} = 1"></b>`, hrender.H{"K": "q"}, `<b data-on:input__debounce.500ms="$_q = 1"></b>`},
		{"name attribute is glued", `<b data-bind="{{ .K }}" data-indicator:_x="{{ .K }}"></b>`, hrender.H{"K": "name"}, `<b data-bind="name" data-indicator:_x="name"></b>`},
		{"single quotes", `<b data-show="$k == '{{ .S }}'"></b>`, hrender.H{"S": `O'Brien`}, `<b data-show="$k == 'O\u0027Brien'"></b>`},
		{"double quotes as entities", `<b data-text="&quot;{{ .S }}&quot;"></b>`, hrender.H{"S": `a"b`}, `<b data-text="&quot;a\u0022b&quot;"></b>`},
		{"template literal", "<b data-text=\"`{{ .S }}`\"></b>", hrender.H{"S": "${$x}`"}, "<b data-text=\"`\\u0024{\\u0024x}\\u0060`\"></b>"},
		{"substitution in a template literal is code", "<b data-text=\"`a ${ {{ .N }} } b`\"></b>", hrender.H{"N": 1}, "<b data-text=\"`a ${ 1 } b`\"></b>"},
		{"single-quoted attribute", `<b data-show='$k == "{{ .S }}"'></b>`, hrender.H{"S": `a"b'`}, `<b data-show='$k == "a\u0022b\u0027"'></b>`},
		{"escaped quote stays in the string", `<b data-text="'it\'s {{ .S }}'"></b>`, hrender.H{"S": `'`}, `<b data-text="'it\'s \u0027'"></b>`},
		{"quotes and braces inside the action", `<b data-show="{{ index .M "a}}'b" }} > 0" title="{{ "x" }}"></b>`, hrender.H{"M": map[string]int{"a}}'b": 4}}, `<b data-show="4 > 0" title="x"></b>`},
		{"control actions inside the value", `<b data-show="{{ if .A }}$a{{ else }}$b{{ end }} && {{ $v := .N }}{{ $v }} > {{ range .L }}{{ . }}{{ end }}"></b>`, hrender.H{"A": true, "N": 1, "L": []int{2}}, `<b data-show="$a && 1 > 2"></b>`},
		{"trim markers", `<b data-show="{{- .N -}}"></b>`, hrender.H{"N": 7}, `<b data-show="7"></b>`},
		{"data-attr and data-class keys", `<b data-attr:aria-label="'{{ .S }}'" data-class:active="{{ .B }}"></b>`, hrender.H{"S": "a'b", "B": false}, `<b data-attr:aria-label="'a\u0027b'" data-class:active="false"></b>`},
		{"data-style is CSS for html/template", `<b data-style="{color: $_{{ .K }}, width: {{ .N }}}"></b>`, hrender.H{"K": "c", "N": 2}, `<b data-style="{color: $_c, width: 2}"></b>`},
		{"dynamic data-on name keeps its kind", `<b data-on:{{ .E }}="$_{{ .K }} = 1"></b>`, hrender.H{"E": "click", "K": "x"}, `<b data-on:click="$_x = 1"></b>`},
		{"other data attributes untouched", `<b data-bs-toggle="{{ .S }}" data-foo="'{{ .S }}'" title="{{ .S }}"></b>`, hrender.H{"S": "a'b"}, `<b data-bs-toggle="a&#39;b" data-foo="'a&#39;b'" title="a&#39;b"></b>`},
		{"comment and script skipped", "<!-- <b data-show=\"{{ .S }}\"> --><script>let a = '<b data-show=\"x\">'</script><b data-show=\"{{ .N }}\"></b>", hrender.H{"S": "s", "N": 1}, "<script>let a = '<b data-show=\"x\">'</script><b data-show=\"1\"></b>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var rep report
			got, err := render(rep.opts(true), tt.page, tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("\ngot  %s\nwant %s", got, tt.want)
			}
		})
	}
}

// html/template already escapes data-on:* as JavaScript; the plugin leaves
// strings and values there alone.
func Test_DataOnKeepsHTMLTemplateEscaping(t *testing.T) {
	page := `<b data-on:click="@get({{ .URL }}); x = '{{ .S }}'"></b>`
	data := hrender.H{"URL": "/a?b=1", "S": "a'b"}
	got, err := render(dstar.Options{Strict: true}, page, data)
	if err != nil {
		t.Fatal(err)
	}
	r := hrender.NewHTMLRender(fstest.MapFS{"pages/p.html": {Data: []byte(page)}}, true)
	want, err := r.RenderS("pages/p", data)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func Test_Offences(t *testing.T) {
	tests := []struct {
		name, page string
		data       any
		today      string
	}{
		{"plain string in value position", "<p>\n<b data-signals=\"{d: {{ .D }}}\"></b>", hrender.H{"D": "0,92"}, "<p>\n<b data-signals=\"{d: 0,92}\"></b>"},
		{"stringer in value position", "<p>\n<b data-show=\"{{ .E }}\"></b>", hrender.H{"E": errors.New("boom")}, "<p>\n<b data-show=\"boom\"></b>"},
		{"typed string in value position", "<p>\n<b data-show=\"{{ .H }}\"></b>", hrender.H{"H": template.HTML("$a")}, "<p>\n<b data-show=\"$a\"></b>"},
		{"glued to a name", "<p>\n<b data-show=\"$_x{{ .K }}\"></b>", hrender.H{"K": "a b"}, "<p>\n<b data-show=\"$_xa b\"></b>"},
		{"glued in data-on", "<p>\n<b data-on:click=\"$_{{ .K }} = 1\"></b>", hrender.H{"K": "a;alert(1)"}, "<p>\n<b data-on:click=\"$_&#34;a;alert(1)&#34; = 1\"></b>"},
	}
	for _, tt := range tests {
		t.Run(tt.name+", strict", func(t *testing.T) {
			var rep report
			_, err := render(rep.opts(true), tt.page, tt.data)
			if err == nil || !strings.Contains(err.Error(), "pages/p:2") {
				t.Fatalf("got %v, want an error naming pages/p:2", err)
			}
			if rep.sites != nil {
				t.Errorf("strict mode reported %v", rep.sites)
			}
		})
		t.Run(tt.name+", warn", func(t *testing.T) {
			var rep report
			r := hrender.NewHTMLRender(fstest.MapFS{"pages/p.html": {Data: []byte(tt.page)}}, true)
			r.Use(dstar.New(rep.opts(false)))
			for range 2 {
				got, err := r.RenderS("pages/p", tt.data)
				if err != nil {
					t.Fatal(err)
				}
				if got != tt.today {
					t.Errorf("got %s, want the output without the plugin, %s", got, tt.today)
				}
			}
			if len(rep.sites) != 1 || rep.sites[0] != "pages/p:2" {
				t.Errorf("reported %v, want pages/p:2 once", rep.sites)
			}
		})
	}
}

func Test_DefineBlocksAreRewritten(t *testing.T) {
	r := hrender.NewHTMLRender(fstest.MapFS{
		"pages/p.html":      {Data: []byte(`{{ template "row" . }}`)},
		"components/c.html": {Data: []byte("{{ define \"row\" }}\n<b data-show=\"{{ .S }}\"></b>{{ end }}")},
	}, true)
	r.Use(dstar.New(dstar.Options{Strict: true}))
	if _, err := r.RenderS("pages/p", hrender.H{"S": "x"}); err == nil || !strings.Contains(err.Error(), "components/c:2") {
		t.Fatalf("got %v, want an error naming components/c:2", err)
	}
}

func Test_ExtraExpressionAttributes(t *testing.T) {
	page := `<b data-fade-down="$a == '{{ .S }}'" data-other="'{{ .S }}'"></b>`
	r := hrender.NewHTMLRender(fstest.MapFS{"p.html": {Data: []byte(page)}}, true)
	r.Use(dstar.New(dstar.Options{Strict: true, Expressions: []string{"fade-down"}}))
	got, err := r.RenderS("p", hrender.H{"S": "x'y"})
	if want := `<b data-fade-down="$a == 'x\u0027y'" data-other="'x&#39;y'"></b>`; err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

func Test_HTMLEscaperInExpressionIsALoadError(t *testing.T) {
	r := hrender.NewHTMLRender(fstest.MapFS{"p.html": {Data: []byte("<b data-show=\"$a == '{{ .S | html }}'\"></b>")}}, true)
	r.Use(dstar.New(dstar.Options{}))
	if err := r.Load(); err == nil || !strings.Contains(err.Error(), "p:1") {
		t.Errorf("got %v, want an error at p:1", err)
	}
}

func Test_Routes(t *testing.T) {
	page := "<a href=\"items\">\n<a href=\"items/{{ .ID }}\" title=\"/nope\">\n<a href=\"https://x.org/nope\"><a href=\"#top\"><a href=\"mailto:a@b.c\">\n" +
		"<link href=\"assets/x.css\">\n" +
		"<b data-on:click=\"@post('items?x=1'); @get(`items/${$id}`)\" data-init=\"@get(&quot;items/{{ .ID }}&quot;)\">\n" +
		"<b data-on:click=\"@delete('items/old?id={{ .ID }}')\">\n" +
		"<b data-on:click=\"@patch('/abs')\" data-bs-x=\"@get('/nope')\">\n" +
		"<a href=\"lost?a=1#b\">\n" +
		"<b data-on:click=\"@put('items/' + $id); @get('items/' +$id + '/x')\">"
	var asked []string
	r := hrender.NewHTMLRender(fstest.MapFS{"pages/p.html": {Data: []byte(page)}}, true)
	r.Use(dstar.New(dstar.Options{Routes: func(method, path string) bool {
		asked = append(asked, method+" "+path)
		return path != "items/old" && path != "lost"
	}}))
	err := r.Load()
	want := []string{"GET items", "POST items", "DELETE items/old", "PATCH /abs", "GET lost"}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	if err == nil || !strings.Contains(err.Error(), "pages/p:6: no route for DELETE items/old") || !strings.Contains(err.Error(), "pages/p:8: no route for GET lost") {
		t.Errorf("got %v, want errors at pages/p:6 and pages/p:8", err)
	}
	if err := r.Load(); err == nil {
		t.Error("the second load of the same templates passed")
	}
}

func Test_UndeclaredSignals(t *testing.T) {
	p := dstar.New(dstar.Options{})
	r := hrender.NewHTMLRender(fstest.MapFS{
		"pages/a.html": {Data: []byte("<b data-signals=\"{count: 0, 'quoted': 1, nested: {inner: 2}, _{{ .K }}Open: false}\" data-signals:user-name__ifmissing=\"''\">\n" +
			"<input data-bind:email data-bind=\"plain\" data-ref=\"box\" data-indicator:_busy data-computed:total=\"$count * 2\">\n" +
			"<b data-show=\"$count && $quoted && $nested.inner && $userName && $email && $plain && $box && $_busy && $total\">\n" +
			"<b data-text=\"$missing + '$notASignal' + `${$inTemplate}` + $_{{ .K }}Open\" data-on:click=\"$fromServer = 1\" data-bs-x=\"$ignored\">")},
		"pages/b.html": {Data: []byte("<b data-show=\"$missing\" data-text=\"{{ .X }}\">")},
		"pages/c.html": {Data: []byte("<b data-signals:snake_x__case.snake data-signals:keep-me__case.kebab>\n<b data-show=\"$snake_x || $keep\">")},
	}, true)
	r.Use(p)
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	want := []dstar.SignalUse{{"fromServer", "pages/a:4"}, {"inTemplate", "pages/a:4"}, {"keep", "pages/c:2"}, {"missing", "pages/a:4"}}
	if got := p.UndeclaredSignals(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

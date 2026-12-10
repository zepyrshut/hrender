// Package dstar is an hrender plugin that escapes {{ }} actions inside Datastar
// expression attributes by their position in the expression.
//
// html/template sees data-on:* as JavaScript, but every other Datastar
// attribute (data-show, data-signals, data-text…) as plain text, so a value
// there is only HTML-escaped and '{{ .X }}' lets a quote through. This plugin
// classifies each action inside a Datastar expression attribute:
//
//   - Glued to a name ($_sched{{ .Index }}, _{{ $k }}Open): only letters,
//     digits, _ and . are accepted, and the value is written as code. Also in
//     data-on:*, so data-on:click="$_{{ $k }}Open = true" works. Every action
//     in a name attribute (data-bind, data-ref, data-indicator) is glued.
//   - Inside a JS string ('…', &quot;…&quot;, `…`): escaped as a JS string.
//     In data-on:* html/template already does it, and is left alone.
//   - Elsewhere: numbers and booleans as they are, template.JS as code, nil as
//     nothing, any other value as JSON, and a plain string is an offence. In
//     data-on:* html/template turns a string into a JS literal, and is left
//     alone.
//
// Only the attributes Datastar evaluates, plus Options.Expressions, are touched:
// data-bs-toggle and any other data-* attribute keep html/template's escaping.
//
// The source is scanned without running JavaScript, so three cases are not
// understood and fall back to html/template's escaping without an error: a
// regular expression or a JS comment holding an odd quote, quotes opened in one
// {{ if }} branch and closed in another, and a {{ template }} inside the
// attribute, whose actions are not looked at.
package dstar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/template/parse"
)

type Options struct {
	// Strict makes an offence a render error naming file:line. Otherwise the
	// action renders as it would without the plugin and the site is reported
	// once.
	Strict bool
	// Report receives each offending site ("pages/x:12") in warn mode. Nil
	// means slog.Warn.
	Report func(site string, err error)
	// Routes, if set, is asked at load time about every literal URL of a
	// Datastar action (@get('/x')…) and of an <a href>, with the query and
	// fragment cut off; false is a load error naming file:line. The URL is
	// passed as written, relative or not.
	Routes func(method, path string) bool
	// Expressions names extra attributes whose value is a Datastar expression,
	// such as those of your own Datastar plugins: "fade-down" for data-fade-down.
	Expressions []string
}

type Plugin struct {
	opts     Options
	reported sync.Map

	mu       sync.Mutex
	lastFile string
	lastSrc  string
	sites    map[int]site
	err      error
	signals  map[string]fileSignals // by template file
	errs     []error                // of the tree being rewritten
}

type site struct {
	fn   string // escaper function
	at   string // file:line
	ctxt string // html/template's context for the attribute value
}

// New returns the plugin, to pass to hrender's Use.
func New(opts Options) *Plugin {
	if opts.Report == nil {
		opts.Report = func(site string, err error) {
			slog.Warn("dstar: Datastar expression", "site", site, "err", err)
		}
	}
	return &Plugin{opts: opts}
}

const (
	fnIdent  = "_dstar_ident"
	fnQuoted = "_dstar_quoted"
	fnValue  = "_dstar_value"
)

func (p *Plugin) Funcs() template.FuncMap {
	return template.FuncMap{
		"signals": Signals,
		fnIdent:   p.ident,
		fnQuoted:  quoted,
		fnValue:   p.value,
	}
}

// Signals writes v as JSON for a Datastar expression:
// data-signals="{{ signals .Form }}".
func Signals(v any) (template.JS, error) {
	b, err := marshal(v)
	return template.JS(b), err
}

// marshal is json.Marshal with \ written as \u005c. Datastar splits an
// expression into statements with a regexp that reads \" as an escaped quote
// even after another \, so "a\\" followed by a string with ; breaks it.
// In JSON output every \ starts an escape, so a plain replace is safe.
func marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	return bytes.ReplaceAll(b, []byte(`\\`), []byte(`\u005c`)), err
}

// Parsed appends the escaper of its position to every output action inside a
// Datastar expression attribute.
func (p *Plugin) Parsed(tree *parse.Tree, src string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if tree.ParseName != p.lastFile || src != p.lastSrc {
		p.lastFile, p.lastSrc = tree.ParseName, src
		attrs := scanAttrs(src)
		for i, a := range attrs {
			base, _, _, ok := splitName(a)
			attrs[i].extra = ok && slices.Contains(p.opts.Expressions, base)
		}
		p.sites = classify(tree.ParseName, src, attrs)
		if p.signals == nil {
			p.signals = map[string]fileSignals{}
		}
		p.signals[tree.ParseName] = scanSignals(tree.ParseName, src, attrs)
		p.err = nil
		if p.opts.Routes != nil {
			p.err = checkRoutes(p.opts.Routes, tree.ParseName, src, attrs)
		}
	}
	if p.err != nil {
		return p.err
	}
	if len(p.sites) > 0 && tree.Root != nil {
		p.errs = nil
		p.rewrite(tree.Root)
		return errors.Join(p.errs...)
	}
	return nil
}

func (p *Plugin) rewrite(n parse.Node) {
	switch x := n.(type) {
	case *parse.ListNode:
		if x == nil {
			return
		}
		for _, c := range x.Nodes {
			p.rewrite(c)
		}
	case *parse.IfNode:
		p.rewrite(x.List)
		p.rewrite(x.ElseList)
	case *parse.RangeNode:
		p.rewrite(x.List)
		p.rewrite(x.ElseList)
	case *parse.WithNode:
		p.rewrite(x.List)
		p.rewrite(x.ElseList)
	case *parse.ActionNode:
		s, ok := p.sites[int(x.Pos)]
		if !ok || len(x.Pipe.Decl) > 0 {
			return
		}
		switch lastIdent(x.Pipe) {
		case "urlquery":
			return // html/template requires it last, and its output has no quotes
		case "html":
			p.errs = append(p.errs, fmt.Errorf("%s: | html in a Datastar expression lets quotes through once the browser decodes them; drop it", s.at))
			return
		}
		args := []parse.Node{parse.NewIdentifier(s.fn).SetPos(x.Pos)}
		if s.fn != fnQuoted {
			args = append(args, str(s.at, x.Pos))
		}
		args = append(args, str(s.ctxt, x.Pos))
		x.Pipe.Cmds = append(x.Pipe.Cmds, &parse.CommandNode{NodeType: parse.NodeCommand, Pos: x.Pos, Args: args})
	}
}

func lastIdent(pipe *parse.PipeNode) string {
	if id, ok := pipe.Cmds[len(pipe.Cmds)-1].Args[0].(*parse.IdentifierNode); ok {
		return id.Ident
	}
	return ""
}

func str(s string, pos parse.Pos) *parse.StringNode {
	return &parse.StringNode{NodeType: parse.NodeString, Pos: pos, Quoted: strconv.Quote(s), Text: s}
}

// classify maps the first-token offset of every action inside a Datastar
// expression attribute to the escaper of its position.
func classify(file, src string, attrs []attr) map[int]site {
	sites := map[int]site{}
	for _, a := range attrs {
		k := kindOf(a)
		if k == notDatastar || len(a.actions) == 0 {
			continue
		}
		ctxt := htmlContext(a.name)
		holes := 0
		walkJS(a.value, func(i int, inString bool, _ int) {
			if a.value[i] != hole {
				return
			}
			pos := a.actions[holes]
			holes++
			if pos < 0 {
				return
			}
			prev, next := around(a.value, i)
			var fn string
			switch {
			case k == name, !inString && (isWord(prev) || prev == '$' || prev == '.' || isWord(next)):
				fn = fnIdent
			case k == on, inString && ctxt != "":
				// html/template escapes these itself, as JS, as a CSS string or
				// as a URL; none of them lets a quote through.
				return
			case inString:
				fn = fnQuoted
			default:
				fn = fnValue
			}
			sites[pos] = site{fn: fn, at: at(file, src, pos), ctxt: ctxt}
		})
	}
	return sites
}

func at(file, src string, pos int) string {
	return fmt.Sprintf("%s:%d", file, 1+strings.Count(src[:pos], "\n"))
}

var (
	actionCall = regexp.MustCompile("@(get|post|put|patch|delete)\\(\\s*(['\"`])")
	hasScheme  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// checkRoutes asks routes about every literal URL of a Datastar action and of
// an <a href>. A URL with a {{ }} in its path, or built by joining strings, is
// skipped; one with a {{ }} only in its query is checked.
func checkRoutes(routes func(method, path string) bool, file, src string, attrs []attr) error {
	var errs []error
	check := func(method, url string, pos int) {
		path, _, _ := strings.Cut(url, "#")
		path, _, _ = strings.Cut(path, "?")
		if path != "" && strings.IndexByte(path, hole) < 0 && !routes(method, path) {
			errs = append(errs, fmt.Errorf("%s: no route for %s %s", at(file, src, pos), method, path))
		}
	}
	for _, a := range attrs {
		if a.tag == "a" && a.name == "href" && !a.dynName &&
			!hasScheme.MatchString(a.value) && !strings.HasPrefix(a.value, "//") {
			check("GET", a.value, a.pos)
		}
		if k := kindOf(a); k != expr && k != on {
			continue
		}
		for _, m := range actionCall.FindAllStringSubmatchIndex(a.value, -1) {
			quote, rest := a.value[m[4]], a.value[m[1]:]
			end := strings.IndexByte(rest, quote)
			if end < 0 {
				continue
			}
			url := rest[:end]
			// A literal joined with + or holding ${} is only the start of the URL.
			joined := strings.HasPrefix(strings.TrimLeft(rest[end+1:], " \t\n"), "+")
			if joined || quote == '`' && strings.Contains(url, "${") {
				continue
			}
			check(strings.ToUpper(a.value[m[2]:m[3]]), url, a.pos)
		}
	}
	return errors.Join(errs...)
}

type kind int

const (
	notDatastar kind = iota
	expr             // the value is a Datastar expression
	on               // an expression html/template already treats as JS
	name             // the value is a signal name
)

var exprAttrs = map[string]bool{
	"attr": true, "class": true, "computed": true, "effect": true, "init": true,
	"show": true, "signals": true, "style": true, "text": true,
	"json-signals": true, "custom-validity": true, "replace-url": true, "view-transition": true,
}

var nameAttrs = map[string]bool{"bind": true, "ref": true, "indicator": true}

func kindOf(a attr) kind {
	base, _, _, ok := splitName(a)
	switch {
	case !ok:
		return notDatastar
	case base == "on" || strings.HasPrefix(base, "on-"):
		return on
	case exprAttrs[base], a.extra:
		return expr
	case nameAttrs[base]:
		return name
	}
	return notDatastar
}

// splitName splits data-base:key__mods. ok is false for a name that isn't
// data-* or whose base is cut by an action.
func splitName(a attr) (base, key, mods string, ok bool) {
	rest, ok := strings.CutPrefix(a.name, "data-")
	if !ok {
		return "", "", "", false
	}
	end := len(rest)
	if i := strings.IndexByte(rest, ':'); i >= 0 {
		end = i
	}
	if i := strings.Index(rest, "__"); i >= 0 && i < end {
		end = i
	}
	if a.dynName && end == len(rest) {
		return "", "", "", false
	}
	base, rest = rest[:end], rest[end:]
	if r, ok := strings.CutPrefix(rest, ":"); ok {
		key, mods, _ = strings.Cut(r, "__")
	} else {
		mods = strings.TrimPrefix(rest, "__")
	}
	return base, key, mods, true
}

// htmlContext mirrors html/template's attrType for a data-* name, so the
// escaper returns the type html/template passes through unchanged.
func htmlContext(name string) string {
	name = strings.TrimPrefix(name, "data-")
	switch {
	case strings.HasPrefix(name, "on"):
		return "js"
	case name == "style":
		return "css"
	case strings.Contains(name, "src") || strings.Contains(name, "uri") || strings.Contains(name, "url"):
		return "url"
	}
	return ""
}

func wrap(ctxt, s string) any {
	switch ctxt {
	case "js":
		return template.JS(s)
	case "css":
		return template.CSS(s)
	case "url":
		return template.URL(s)
	}
	return s
}

var identRe = regexp.MustCompile(`^[A-Za-z0-9_.]*$`)

func (p *Plugin) ident(at, ctxt string, v any) (any, error) {
	s := text(v)
	if !identRe.MatchString(s) {
		return p.offend(at, v, fmt.Errorf("%q is glued to a name: only letters, digits, _ and . are allowed", s))
	}
	return wrap(ctxt, s), nil
}

func quoted(ctxt string, v any) any {
	return wrap(ctxt, jsString(text(v)))
}

func (p *Plugin) value(at, ctxt string, v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return wrap(ctxt, ""), nil
	case template.JS:
		return wrap(ctxt, string(x)), nil
	case json.Marshaler:
	case fmt.Stringer, error:
		return p.offend(at, v, fmt.Errorf("%T prints as text %q in a Datastar expression: quote it or pass template.JS", v, text(v)))
	default:
		if reflect.ValueOf(v).Kind() == reflect.String {
			return p.offend(at, v, fmt.Errorf("plain string %q in a Datastar expression: quote it or pass template.JS", v))
		}
	}
	b, err := marshal(v)
	if err != nil {
		return p.offend(at, v, err)
	}
	return wrap(ctxt, string(b)), nil
}

func (p *Plugin) offend(at string, v any, err error) (any, error) {
	if p.opts.Strict {
		return nil, fmt.Errorf("%s: %w", at, err)
	}
	if _, seen := p.reported.LoadOrStore(at, true); !seen {
		p.opts.Report(at, err)
	}
	return v, nil
}

// text prints v as html/template would: pointers followed, nil as nothing.
func text(v any) string {
	r := reflect.ValueOf(v)
	for r.Kind() == reflect.Pointer && !r.IsNil() {
		if _, ok := r.Interface().(fmt.Stringer); ok {
			break
		}
		if _, ok := r.Interface().(error); ok {
			break
		}
		r = r.Elem()
	}
	if !r.IsValid() || r.Kind() == reflect.Pointer && r.IsNil() {
		return ""
	}
	return fmt.Sprint(r.Interface())
}

// jsString escapes s for any JS string literal ('…', "…" or `…`), \ as
// \u005c for the same reason as marshal. $ is escaped so `…${…}` can't open a
// substitution; Datastar skips strings when it rewrites $signals and @actions.
func jsString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 || strings.ContainsRune("\\'\"`$<>&", r) || r == '\u2028' || r == '\u2029':
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

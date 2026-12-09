package hrender

import (
	"fmt"
	"html/template"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"text/template/parse"
	"time"
)

func Test_LoadReportsBrokenTemplateNotRendered(t *testing.T) {
	mockFS := fstest.MapFS{
		"pages/a.html":                {Data: []byte(`<p>a</p>`)},
		"fragments/only-from-go.html": {Data: []byte("ok\n{{ nope }}")},
	}
	err := NewHTMLRender(mockFS, true).Load()
	if err == nil || !strings.Contains(err.Error(), "fragments/only-from-go:2") {
		t.Fatalf("got %v, want an error naming fragments/only-from-go:2", err)
	}
}

func Test_ErrorsNameThePageAndItsLine(t *testing.T) {
	mockFS := fstest.MapFS{
		"layouts/main.html": {Data: []byte("<html>\n\n\n\n<body>{{ embed }}</body></html>")},
		"pages/a.html":      {Data: []byte("<p>\n\n{{ .X.Y }}</p>")},
	}
	_, err := NewHTMLRender(mockFS, true).RenderS("pages/a", H{"X": 1}, "layouts/main")
	if err == nil || !strings.Contains(err.Error(), "pages/a:3") {
		t.Fatalf("got %v, want an error at pages/a:3", err)
	}
}

func Test_TemplateDefinedTwiceIsAnError(t *testing.T) {
	mockFS := fstest.MapFS{
		"fragments/a.html": {Data: []byte(`{{ define "row" }}a{{ end }}`)},
		"fragments/b.html": {Data: []byte(`{{ define "row" }}b{{ end }}`)},
	}
	if err := NewHTMLRender(mockFS, true).Load(); err == nil || !strings.Contains(err.Error(), `"row"`) {
		t.Fatalf("got %v, want an error about row", err)
	}
}

func Test_EmbedMustBeInsideALayout(t *testing.T) {
	mockFS := fstest.MapFS{
		"p.html":     {Data: []byte(`p`)},
		"self.html":  {Data: []byte(`x{{ embed }}`)},
		"attr.html":  {Data: []byte(`<a title="{{ embed }}"></a>`)},
		"none.html":  {Data: []byte(`<main></main>`)},
		"twice.html": {Data: []byte(`{{ embed }}{{ embed }}`)},
		"ok.html":    {Data: []byte(`<main>{{- embed -}}</main>`)},
	}
	r := NewHTMLRender(mockFS, true)
	if _, err := r.RenderS("self", nil); err == nil {
		t.Error("embed in a page without layout rendered")
	}
	for _, layout := range []string{"attr", "none", "twice"} {
		if _, err := r.RenderS("p", nil, layout); err == nil {
			t.Errorf("layout %s rendered", layout)
		}
	}
	if got, err := r.RenderS("p", nil, "ok"); err != nil || got != "<main>p</main>" {
		t.Errorf("got %q, %v", got, err)
	}
}

func Test_IncludeRendersFromTheSameSet(t *testing.T) {
	for _, cache := range []bool{true, false} {
		mockFS := fstest.MapFS{
			"components/icons/a.html": {Data: []byte(`<i>{{ . }}</i>`)},
			"pages/p.html":            {Data: []byte(`<a title="{{ include "components/icons/a" "q" }}">{{ include (printf "components/icons/%s" "a") 1 }}</a>`)},
		}
		got, err := NewHTMLRender(mockFS, cache).RenderS("pages/p", nil)
		if want := `<a title="q">` + "<i>1</i></a>"; err != nil || got != want {
			t.Errorf("cache %v: got %q, %v; want %q", cache, got, err, want)
		}
	}
}

func Test_ReloadOnlyWithoutCache(t *testing.T) {
	for _, cache := range []bool{true, false} {
		mockFS := fstest.MapFS{"p.html": {Data: []byte(`old`), ModTime: time.Unix(1, 0)}}
		r := NewHTMLRender(mockFS, cache)
		if _, err := r.RenderS("p", nil); err != nil {
			t.Fatal(err)
		}
		mockFS["p.html"] = &fstest.MapFile{Data: []byte(`new`), ModTime: time.Unix(2, 0)}
		got, _ := r.RenderS("p", nil)
		if want := map[bool]string{true: "old", false: "new"}[cache]; got != want {
			t.Errorf("cache %v: got %q, want %q", cache, got, want)
		}
	}
}

type upperPlugin struct{ seen []string }

func (p *upperPlugin) Funcs() template.FuncMap {
	return template.FuncMap{"_upper": strings.ToUpper}
}

func (p *upperPlugin) Parsed(tree *parse.Tree, src string) error {
	p.seen = append(p.seen, tree.Name)
	for _, n := range tree.Root.Nodes {
		if a, ok := n.(*parse.ActionNode); ok {
			if strings.Contains(src[a.Pos:], "reject") {
				return fmt.Errorf("%s: rejected", tree.Name)
			}
			a.Pipe.Cmds = append(a.Pipe.Cmds, &parse.CommandNode{NodeType: parse.NodeCommand, Args: []parse.Node{parse.NewIdentifier("_upper")}})
		}
	}
	return nil
}

func Test_PluginRewritesAndRejectsTrees(t *testing.T) {
	mockFS := fstest.MapFS{"p.html": {Data: []byte(`<b>{{ . }}</b>{{ define "d" }}{{ . }}{{ end }}`)}}
	r := NewHTMLRender(mockFS, true)
	p := &upperPlugin{}
	r.Use(p)
	got, err := r.RenderS("p", "x")
	if err != nil || got != "<b>X</b>" {
		t.Fatalf("got %q, %v", got, err)
	}
	if strings.Join(p.seen, ",") != "d,p" && strings.Join(p.seen, ",") != "p,d" {
		t.Errorf("plugin saw %v, want p and d", p.seen)
	}

	r = NewHTMLRender(fstest.MapFS{"p.html": {Data: []byte(`{{ "reject" }}`)}}, true)
	r.Use(&upperPlugin{})
	if err := r.Load(); err == nil {
		t.Error("the plugin error did not stop the load")
	}
}

func Test_ConcurrentRenders(t *testing.T) {
	for _, cache := range []bool{true, false} {
		mockFS := fstest.MapFS{
			"layouts/l.html":    {Data: []byte(`<main>{{ embed }}</main>`)},
			"pages/a.html":      {Data: []byte(`{{ template "components/c" . }}{{ include "components/c" . }}`)},
			"components/c.html": {Data: []byte(`<a href="/x?q={{ . }}">{{ . }}</a>`)},
		}
		r := NewHTMLRender(mockFS, cache)
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Go(func() {
				for range 50 {
					if _, err := r.RenderS("pages/a", i, "layouts/l"); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		wg.Wait()
	}
}

func Test_EscapingDoesNotDependOnRenderOrder(t *testing.T) {
	mockFS := fstest.MapFS{
		"x.html": {Data: []byte(`save({{ . }})`)},
		"p.html": {Data: []byte(`<b data-on:click="{{ template "x" . }}"></b>`)},
	}
	v := `" onmouseover=alert(1) x="`
	want, err := NewHTMLRender(mockFS, true).RenderS("p", v)
	if err != nil {
		t.Fatal(err)
	}
	r := NewHTMLRender(mockFS, true)
	if _, err := r.RenderS("x", v); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.RenderS("p", v); got != want {
		t.Errorf("after rendering x alone, p is %q; alone it is %q", got, want)
	}
}

func Test_LoadReportsEscapingErrors(t *testing.T) {
	mockFS := fstest.MapFS{"fragments/open.html": {Data: []byte(`<a href="{{ . }}`)}}
	if err := NewHTMLRender(mockFS, true).Load(); err == nil {
		t.Error("a template ending inside an attribute loaded")
	}
}

func Test_ReloadModeLoadKeepsFingerprint(t *testing.T) {
	mockFS := fstest.MapFS{"p.html": {Data: []byte(`p`)}}
	r := NewHTMLRender(mockFS, false)
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	set := r.set.Load()
	if _, err := r.RenderS("p", nil); err != nil {
		t.Fatal(err)
	}
	if r.set.Load() != set {
		t.Error("the first render after Load parsed the templates again")
	}
}

func Test_PluginFuncsCannotShadowFuncs(t *testing.T) {
	r := NewHTMLRender(fstest.MapFS{"p.html": {Data: []byte(`p`)}}, true)
	r.AddFunc("_upper", strings.ToLower)
	r.Use(&upperPlugin{})
	if err := r.Load(); err == nil || !strings.Contains(err.Error(), "_upper") {
		t.Errorf("got %v, want an error about _upper", err)
	}
}

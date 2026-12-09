package hrender

import (
	"html/template"
	"strings"
	"testing"
	"testing/fstest"
)

func Test_LoadErrorIsReturnedOnEveryRender(t *testing.T) {
	mockFS := fstest.MapFS{
		"components/broken.html": {Data: []byte(`{{ if }}`)},
		"pages/a.html":           {Data: []byte(`<p>a</p>`)},
	}
	r := NewHTMLRender(mockFS, true)
	for i := 0; i < 2; i++ {
		if _, err := r.RenderS("pages/a", nil); err == nil || !strings.Contains(err.Error(), "components/broken") {
			t.Fatalf("render %d: got %v, want the error of components/broken", i+1, err)
		}
	}
}

func Test_DictRejectsBadArguments(t *testing.T) {
	for _, args := range [][]any{{"Label"}, {"Label", "x", "Tone"}, {1, "x"}} {
		if _, err := Dict(args...); err == nil {
			t.Errorf("Dict(%v): want error", args)
		}
	}
	mockFS := fstest.MapFS{"pages/a.html": {Data: []byte(`{{ template "components/b" dict "Label" "x" "Tone" }}`)}, "components/b.html": {Data: []byte(`{{ .Label }}`)}}
	if _, err := NewHTMLRender(mockFS, true).RenderS("pages/a", nil); err == nil {
		t.Error("an odd dict call in a template rendered without error")
	}
}

func Test_AttrsEscapesAndSorts(t *testing.T) {
	got, err := Attrs(map[string]string{"title": `x" onfocus="alert(1)`, "id": "a", "class": ""})
	if err != nil {
		t.Fatal(err)
	}
	if want := template.HTMLAttr(` id="a" title="x&#34; onfocus=&#34;alert(1)"`); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, err := Attrs(map[string]string{`x onclick`: "y"}); err == nil {
		t.Error("an attribute name with a space was accepted")
	}
}

func Test_TwoLayoutsIsAnError(t *testing.T) {
	mockFS := fstest.MapFS{"p.html": {Data: []byte(`p`)}, "l1.html": {Data: []byte(`{{ embed }}`)}, "l2.html": {Data: []byte(`{{ embed }}`)}}
	if _, err := NewHTMLRender(mockFS, true).RenderS("p", nil, "l1", "l2"); err == nil {
		t.Error("a second layout was silently ignored")
	}
}

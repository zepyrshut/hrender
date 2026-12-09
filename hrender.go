package hrender

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"html/template"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"text/template/parse"
)

type (
	H map[string]any

	// Plugin extends HRender at parse time. Funcs are added to the template
	// functions before parsing. Parsed sees every template tree right after it
	// is parsed, with the source of its file (node positions are offsets into
	// src), and may rewrite the tree or reject it with an error.
	Plugin interface {
		Funcs() template.FuncMap
		Parsed(tree *parse.Tree, src string) error
	}

	HRender struct {
		fs      fs.FS
		reload  bool
		funcMap template.FuncMap
		plugins []Plugin

		set    atomic.Pointer[template.Template]
		loadMu sync.Mutex
		stamp  uint64 // fingerprint of the files behind set, in reload mode
	}
)

const (
	ContentType         string = "Content-Type"
	ContentTextHTMLUTF8 string = "text/html; charset=utf-8"
)

// embedMark is what {{ embed }} prints in a layout; the page replaces it.
const embedMark template.HTML = "\x00hrender:embed\x00"

// NewHTMLRender creates a renderer for the templates in fileSystem.
//
// Every .html and .gohtml file is a template named after its path without the
// extension ("fragments/inventory/items-rows"), so there is no need for
// {{ define }}. Pages, layouts, components and fragments live in one set,
// parsed once, by Load or on the first render.
//
// enableCache: if false, the set is parsed again whenever a template file
// changes (size or modification time), so templates can be edited without
// restarting the program.
func NewHTMLRender(fileSystem fs.FS, enableCache bool) *HRender {
	return &HRender{
		fs:     fileSystem,
		reload: !enableCache,
		funcMap: template.FuncMap{
			"dict":  Dict,
			"list":  List,
			"merge": Merge,
			"attrs": Attrs,
		},
	}
}

// AddFunc registers a template function. Call it before Load or the first render.
func (r *HRender) AddFunc(name string, fn any) {
	r.funcMap[name] = fn
}

// Use adds a plugin. Call it before Load or the first render.
func (r *HRender) Use(p Plugin) {
	r.plugins = append(r.plugins, p)
}

// Load parses every template, so a broken template is a startup error instead
// of a failure on the first request that needs it.
func (r *HRender) Load() error {
	r.loadMu.Lock()
	defer r.loadMu.Unlock()
	if !r.reload {
		return r.loadLocked()
	}
	stamp, err := r.fingerprint()
	if err != nil {
		return err
	}
	if err := r.loadLocked(); err != nil {
		return err
	}
	r.stamp = stamp
	return nil
}

// RenderW renders pageName, wrapped in the layout if one is given, and writes it
// to w with the status. Nothing is written if rendering fails.
//
// The layout prints the page where it says {{ embed }}.
func (r *HRender) RenderW(w http.ResponseWriter, status int, pageName string, data any, layoutName ...string) error {
	var buf bytes.Buffer
	if err := r.render(&buf, pageName, data, layoutName); err != nil {
		return err
	}
	w.Header().Set(ContentType, ContentTextHTMLUTF8)
	w.WriteHeader(status)
	_, err := buf.WriteTo(w)
	return err
}

// RenderS is RenderW returning the HTML as a string, e.g. to send it over SSE.
func (r *HRender) RenderS(pageName string, data any, layoutName ...string) (string, error) {
	var buf bytes.Buffer
	if err := r.render(&buf, pageName, data, layoutName); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// Include renders a template by name; templates call it as include, for names
// computed at runtime: {{ include (printf "components/icons/%s" .icon) nil }}.
func (r *HRender) Include(name string, data any) (template.HTML, error) {
	set, err := r.templates()
	if err != nil {
		return "", err
	}
	return include(set, name, data)
}

func include(set *template.Template, name string, data any) (template.HTML, error) {
	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, templateName(name), data); err != nil {
		return "", fmt.Errorf("include %s: %w", name, err)
	}
	return template.HTML(buf.String()), nil
}

func (r *HRender) render(buf *bytes.Buffer, pageName string, data any, layouts []string) error {
	if len(layouts) > 1 {
		return fmt.Errorf("render %s: one layout at most, got %d", pageName, len(layouts))
	}
	set, err := r.templates()
	if err != nil {
		return err
	}
	if err := set.ExecuteTemplate(buf, templateName(pageName), data); err != nil {
		return err
	}
	if bytes.Contains(buf.Bytes(), []byte(embedMark)) {
		return fmt.Errorf("render %s: {{ embed }} outside a layout", pageName)
	}
	if len(layouts) == 0 || layouts[0] == "" {
		return nil
	}

	var out bytes.Buffer
	if err := set.ExecuteTemplate(&out, templateName(layouts[0]), data); err != nil {
		return err
	}
	before, after, ok := bytes.Cut(out.Bytes(), []byte(embedMark))
	if !ok || bytes.Contains(after, []byte(embedMark)) {
		return fmt.Errorf("layout %s: {{ embed }} must appear once, in HTML text", layouts[0])
	}
	page := slices.Clone(buf.Bytes())
	buf.Reset()
	buf.Write(before)
	buf.Write(page)
	buf.Write(after)
	return nil
}

// templates returns the parsed set, parsing it first if needed. In reload mode
// it parses again when the files have changed since the last parse.
func (r *HRender) templates() (*template.Template, error) {
	if set := r.set.Load(); set != nil && !r.reload {
		return set, nil
	}
	r.loadMu.Lock()
	defer r.loadMu.Unlock()
	if !r.reload {
		if r.set.Load() == nil {
			if err := r.loadLocked(); err != nil {
				return nil, err
			}
		}
		return r.set.Load(), nil
	}
	stamp, err := r.fingerprint()
	if err != nil {
		return nil, err
	}
	if set := r.set.Load(); set != nil && stamp == r.stamp {
		return set, nil
	}
	if err := r.loadLocked(); err != nil {
		return nil, err
	}
	r.stamp = stamp
	return r.set.Load(), nil
}

func (r *HRender) loadLocked() error {
	set, err := r.parseAll()
	if err != nil {
		return err
	}
	r.set.Store(set)
	return nil
}

// parseAll parses every template file into one set. Each file is parsed on its
// own first, so two files defining the same template name is an error instead
// of the last one silently winning.
func (r *HRender) parseAll() (*template.Template, error) {
	var set *template.Template
	funcs := maps.Clone(r.funcMap)
	for _, p := range r.plugins {
		for name, fn := range p.Funcs() {
			if _, ok := funcs[name]; ok {
				return nil, fmt.Errorf("loading templates: plugin function %q is already defined", name)
			}
			funcs[name] = fn
		}
	}
	funcs["embed"] = func() template.HTML { return embedMark }
	funcs["include"] = func(name string, data any) (template.HTML, error) { return include(set, name, data) }
	set = template.New("").Funcs(funcs)

	definedIn := map[string]string{}
	err := fs.WalkDir(r.fs, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !isTemplate(file) {
			return err
		}
		src, err := fs.ReadFile(r.fs, file)
		if err != nil {
			return err
		}
		parsed, err := template.New(templateName(file)).Funcs(funcs).Parse(string(src))
		if err != nil {
			return err
		}
		for _, t := range parsed.Templates() {
			if t.Tree == nil {
				continue
			}
			if prev, ok := definedIn[t.Name()]; ok {
				return fmt.Errorf("template %q is defined in %s and in %s", t.Name(), prev, file)
			}
			definedIn[t.Name()] = file
			for _, p := range r.plugins {
				if err := p.Parsed(t.Tree, string(src)); err != nil {
					return err
				}
			}
			if _, err := set.AddParseTree(t.Name(), t.Tree); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("loading templates: %w", err)
	}

	// html/template escapes each tree in place the first time it runs, and a
	// later caller in another context would derive its copy from the escaped
	// tree. Escaping every template in one pass makes the result independent
	// of which page renders first.
	var all strings.Builder
	for _, name := range slices.Sorted(maps.Keys(definedIn)) {
		fmt.Fprintf(&all, "{{ if false }}{{ template %q . }}{{ end }}", name)
	}
	root, err := set.New("hrender:all").Parse(all.String())
	if err != nil {
		return nil, fmt.Errorf("loading templates: %w", err)
	}
	if err := root.Execute(io.Discard, nil); err != nil {
		return nil, fmt.Errorf("loading templates: %w", err)
	}
	return set, nil
}

// fingerprint hashes the name, size and modification time of every template file.
func (r *HRender) fingerprint() (uint64, error) {
	h := fnv.New64a()
	err := fs.WalkDir(r.fs, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !isTemplate(file) {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00", file, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return h.Sum64(), err
}

func isTemplate(file string) bool {
	return strings.HasSuffix(file, ".html") || strings.HasSuffix(file, ".gohtml")
}

func templateName(file string) string {
	if ext := path.Ext(file); ext == ".html" || ext == ".gohtml" {
		return strings.TrimSuffix(file, ext)
	}
	return file
}

func List(values ...any) []any {
	return values
}

func Merge(base any, overlays ...map[string]any) map[string]any {
	out := make(map[string]any)
	switch b := base.(type) {
	case map[string]any:
		maps.Copy(out, b)
	case H:
		maps.Copy(out, b)
	}
	for _, overlay := range overlays {
		maps.Copy(out, overlay)
	}
	return out
}

// Dict creates a map[string]any from a list of key-value pairs, so a template can
// pass several values to another one:
//
//	{{ template "fragments/input" dict "Label" "Username" "Value" .User.Name }}
//
// An odd number of arguments or a key that is not a string is an error, which
// stops the render instead of passing a half-built map.
func Dict(values ...any) (map[string]any, error) {
	if len(values)%2 != 0 {
		return nil, fmt.Errorf("dict: odd number of arguments (%d)", len(values))
	}
	dict := make(map[string]any, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		key, ok := values[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: key %v is %T, not a string", values[i], values[i])
		}
		dict[key] = values[i+1]
	}
	return dict, nil
}

var attrName = regexp.MustCompile(`^[a-zA-Z_:@][a-zA-Z0-9_:.@-]*$`)

// Attrs renders a map as HTML attributes, sorted by name, skipping empty values.
func Attrs(m map[string]string) (template.HTMLAttr, error) {
	var sb strings.Builder
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !attrName.MatchString(k) {
			return "", fmt.Errorf("attrs: invalid attribute name %q", k)
		}
		if v := m[k]; v != "" {
			fmt.Fprintf(&sb, ` %s="%s"`, k, template.HTMLEscapeString(v))
		}
	}
	return template.HTMLAttr(sb.String()), nil
}

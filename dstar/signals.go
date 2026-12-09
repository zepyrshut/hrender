package dstar

import (
	"maps"
	"slices"
	"strings"
)

// SignalUse is a signal read in an expression, with the first place it is read.
type SignalUse struct {
	Name string // the root: form for $form.name
	Site string // file:line
}

type fileSignals struct {
	declared []string
	used     []SignalUse
}

// UndeclaredSignals lists, sorted by name, the signals read as $name in a
// Datastar expression of the loaded templates that no template declares
// (data-signals, data-computed, data-bind, data-ref, data-indicator).
// Signals whose name is built with {{ }} are skipped, and so is everything
// inside a {{ }}: signals that only come from the server show up here.
func (p *Plugin) UndeclaredSignals() []SignalUse {
	p.mu.Lock()
	defer p.mu.Unlock()
	declared := map[string]bool{}
	for _, f := range p.signals {
		for _, n := range f.declared {
			declared[n] = true
		}
	}
	var out []SignalUse
	for _, file := range slices.Sorted(maps.Keys(p.signals)) {
		for _, u := range p.signals[file].used {
			if !declared[u.Name] {
				declared[u.Name] = true
				out = append(out, u)
			}
		}
	}
	slices.SortFunc(out, func(a, b SignalUse) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func scanSignals(file, src string, attrs []attr) fileSignals {
	var f fileSignals
	for _, a := range attrs {
		k := kindOf(a)
		if k == notDatastar {
			continue
		}
		base, key, mods, _ := splitName(a)
		v := a.value
		switch {
		case key != "" && !a.dynName && (base == "signals" || base == "computed" || k == name):
			f.declared = append(f.declared, root(keyCase(key, mods)))
		case k == name && v != "" && strings.IndexByte(v, hole) < 0:
			f.declared = append(f.declared, root(v))
		case base == "signals":
			f.declared = append(f.declared, objectKeys(v)...)
		}
		if k == name {
			continue
		}
		walkJS(v, func(i int, inString bool, _ int) {
			if inString || v[i] != '$' {
				return
			}
			j := i + 1
			for j < len(v) && isWord(v[j]) {
				j++
			}
			if j > i+1 && (j == len(v) || v[j] != hole) {
				f.used = append(f.used, SignalUse{Name: v[i+1 : j], Site: at(file, src, a.pos)})
			}
		})
	}
	return f
}

// objectKeys returns the top-level keys of an object literal, skipping keys
// built with {{ }}.
func objectKeys(v string) []string {
	var keys []string
	expectKey := false
	walkJS(v, func(i int, inString bool, depth int) {
		c := v[i]
		switch {
		case inString:
		case depth == 0 && c == '{', depth == 1 && c == ',':
			expectKey = true
		case depth == 1 && expectKey && !isSpace(c):
			expectKey = false
			var key string
			j := i
			if c == '\'' || c == '"' {
				end := strings.IndexByte(v[i+1:], c)
				if end < 0 {
					return
				}
				key, j = v[i+1:i+1+end], i+end+2
			} else {
				for j < len(v) && (isWord(v[j]) || v[j] == '$') {
					j++
				}
				key = v[i:j]
			}
			j = skipSpaces(v, j)
			if key != "" && strings.IndexByte(key, hole) < 0 && j < len(v) && v[j] == ':' {
				keys = append(keys, root(key))
			}
		}
	})
	return keys
}

// keyCase converts an attribute key as Datastar does: kebab to camel unless a
// __case modifier says otherwise.
func keyCase(key, mods string) string {
	camel := func(s string) string {
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] == '-' && i+1 < len(s) && s[i+1] >= 'a' && s[i+1] <= 'z' {
				i++
				b.WriteByte(s[i] - 'a' + 'A')
				continue
			}
			b.WriteByte(s[i])
		}
		return b.String()
	}
	switch {
	case strings.Contains(mods, "case.kebab"):
		return key
	case strings.Contains(mods, "case.snake"):
		return strings.ReplaceAll(key, "-", "_")
	case strings.Contains(mods, "case.pascal"):
		key = camel(key)
		return strings.ToUpper(key[:1]) + key[1:]
	}
	return camel(key)
}

func root(name string) string {
	name, _, _ = strings.Cut(name, ".")
	return name
}

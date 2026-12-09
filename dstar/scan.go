package dstar

import (
	"html"
	"strings"
	"unicode/utf8"
)

// hole stands for a {{ }} action in a decoded attribute value.
const hole = '\x00'

// attr is an attribute found in a template's source.
type attr struct {
	tag     string
	name    string // lowercased; for a name with an action, the text before it
	dynName bool   // the name contains an action
	pos     int    // offset of the name in the source
	value   string // HTML-decoded value, each action replaced by hole
	actions []int  // offset of the first token of each action in the value, -1 for comments
	extra   bool   // named in Options.Expressions
}

// scanAttrs lists the attributes of every tag in a template source, treating
// each {{ }} action as opaque text so quotes or '>' inside one don't count.
func scanAttrs(src string) []attr {
	var out []attr
	for i := 0; i < len(src); {
		switch {
		case strings.HasPrefix(src[i:], "{{"):
			i, _ = skipAction(src, i)
		case strings.HasPrefix(src[i:], "<!--"):
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				return out
			}
			i += 4 + end + 3
		case src[i] == '<' && i+1 < len(src) && isLetter(src[i+1]):
			var tag string
			tag, i = scanTag(src, i+1, &out)
			switch tag {
			case "script", "style", "textarea", "title":
				i = skipRawText(src, i, tag)
			}
		default:
			i++
		}
	}
	return out
}

// scanTag reads a tag from its name to past its '>', appending its attributes.
func scanTag(src string, i int, out *[]attr) (string, int) {
	start := i
	for i < len(src) && (isLetter(src[i]) || isDigit(src[i]) || src[i] == '-') {
		i++
	}
	tag := strings.ToLower(src[start:i])
	for i < len(src) {
		c := src[i]
		switch {
		case isSpace(c) || c == '/':
			i++
		case c == '>':
			return tag, i + 1
		case strings.HasPrefix(src[i:], "{{"):
			i, _ = skipAction(src, i)
		default:
			a := attr{tag: tag, pos: i}
			nameEnd := -1
			for i < len(src) && !isSpace(src[i]) && !strings.ContainsRune("=>/", rune(src[i])) {
				if strings.HasPrefix(src[i:], "{{") {
					if nameEnd < 0 {
						nameEnd = i
					}
					i, _ = skipAction(src, i)
					continue
				}
				i++
			}
			a.dynName = nameEnd >= 0
			if !a.dynName {
				nameEnd = i
			}
			a.name = strings.ToLower(src[a.pos:nameEnd])
			if j := skipSpaces(src, i); j < len(src) && src[j] == '=' {
				i = scanValue(src, skipSpaces(src, j+1), &a)
			}
			*out = append(*out, a)
		}
	}
	return tag, i
}

func scanValue(src string, i int, a *attr) int {
	var quote byte
	if i < len(src) && (src[i] == '"' || src[i] == '\'') {
		quote = src[i]
		i++
	}
	var b strings.Builder
	lit := i
	for i < len(src) {
		if strings.HasPrefix(src[i:], "{{") {
			b.WriteString(decode(src[lit:i]))
			var first int
			i, first = skipAction(src, i)
			lit = i
			a.actions = append(a.actions, first)
			b.WriteByte(hole)
			continue
		}
		if quote != 0 && src[i] == quote || quote == 0 && (isSpace(src[i]) || src[i] == '>') {
			break
		}
		i++
	}
	b.WriteString(decode(src[lit:i]))
	a.value = b.String()
	if quote != 0 && i < len(src) {
		i++
	}
	return i
}

// skipAction returns the offset past the action starting at i and the offset
// of its first token, which is the Pos text/template gives its node (-1 for a
// comment). It follows text/template's lexer: "}}" inside a quoted, raw or
// character constant doesn't end the action.
func skipAction(src string, i int) (end, first int) {
	j := i + 2
	if j+1 < len(src) && src[j] == '-' && isSpace(src[j+1]) {
		j++
	}
	first = skipSpaces(src, j)
	if strings.HasPrefix(src[first:], "/*") {
		k := strings.Index(src[first:], "*/")
		if k < 0 {
			return len(src), -1
		}
		end := first + k
		k = strings.Index(src[end:], "}}")
		if k < 0 {
			return len(src), -1
		}
		return end + k + 2, -1
	}
	for k := first; k < len(src); {
		switch src[k] {
		case '"', '\'':
			q := src[k]
			for k++; k < len(src) && src[k] != q; k++ {
				if src[k] == '\\' {
					k++
				}
			}
			k++
		case '`':
			e := strings.IndexByte(src[k+1:], '`')
			if e < 0 {
				return len(src), first
			}
			k += e + 2
		case '}':
			if strings.HasPrefix(src[k:], "}}") {
				return k + 2, first
			}
			k++
		default:
			k++
		}
	}
	return len(src), first
}

// decode HTML-decodes attribute text; a NUL becomes U+FFFD, as in browsers,
// which also keeps hole unambiguous.
func decode(s string) string {
	return strings.ReplaceAll(html.UnescapeString(s), string(hole), string(utf8.RuneError))
}

func skipRawText(src string, i int, tag string) int {
	for i < len(src) {
		if strings.HasPrefix(src[i:], "{{") {
			i, _ = skipAction(src, i)
			continue
		}
		if src[i] == '<' && len(src)-i > len(tag)+2 && strings.EqualFold(src[i:i+2+len(tag)], "</"+tag) {
			return i
		}
		i++
	}
	return i
}

// walkJS calls fn for every byte of a Datastar expression, telling whether it
// is inside a JS string literal and, outside strings and template literal
// substitutions, the bracket depth.
func walkJS(v string, fn func(i int, inString bool, depth int)) {
	type frame struct {
		quote byte // 0 for code
		depth int
	}
	stack := []frame{{}}
	for i := 0; i < len(v); i++ {
		top := &stack[len(stack)-1]
		c := v[i]
		if top.quote == 0 {
			depth := top.depth
			if len(stack) > 1 {
				depth = -1
			}
			fn(i, false, depth)
			switch c {
			case '\'', '"', '`':
				stack = append(stack, frame{quote: c})
			case '{', '[', '(':
				top.depth++
			case '}', ']', ')':
				if top.depth == 0 && c == '}' && len(stack) > 1 {
					stack = stack[:len(stack)-1]
				} else if top.depth > 0 {
					top.depth--
				}
			}
			continue
		}
		fn(i, true, -1)
		switch {
		case c == '\\':
			if i++; i < len(v) {
				fn(i, true, -1)
			}
		case c == top.quote:
			stack = stack[:len(stack)-1]
		case top.quote == '`' && c == '$' && i+1 < len(v) && v[i+1] == '{':
			i++
			stack = append(stack, frame{})
		}
	}
}

// around returns the nearest byte before and after i that is not a hole, or 0.
func around(v string, i int) (prev, next byte) {
	for j := i - 1; j >= 0; j-- {
		if v[j] != hole {
			prev = v[j]
			break
		}
	}
	for j := i + 1; j < len(v); j++ {
		if v[j] != hole {
			next = v[j]
			break
		}
	}
	return prev, next
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isWord(c byte) bool   { return isLetter(c) || isDigit(c) || c == '_' }
func isSpace(c byte) bool  { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

func skipSpaces(src string, i int) int {
	for i < len(src) && isSpace(src[i]) {
		i++
	}
	return i
}

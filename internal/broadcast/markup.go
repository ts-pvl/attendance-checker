// Package broadcast sends one message to many students through the Telegram
// bot: audiences, the Markdown the admin types, the queue in the database and
// the worker that sends it. See docs/telegram-broadcasts/.
package broadcast

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"unicode"
)

// MaxLen is Telegram's limit for the text of a message, counted after the
// markup is parsed.
const MaxLen = 4096

// maxURL is the longest address a link may have.
const maxURL = 2048

type Format string

const (
	Plain    Format = "plain"
	Markdown Format = "markdown"
)

// MarkupError says what is wrong and where (Pos counts characters in the
// trimmed text, from 0). Key is the end of an i18n key "bc.err.<Key>".
type MarkupError struct {
	Key string
	Pos int
}

func (e *MarkupError) Error() string { return fmt.Sprintf("markup: %s at %d", e.Key, e.Pos) }

// Rendered is a message ready for Telegram's HTML parse mode.
type Rendered struct {
	HTML string
	Len  int // characters the reader sees, in UTF-16 units like Telegram's limit
}

// Render turns what the admin typed into Telegram HTML. The syntax:
//
//	**bold**  *italic*  __underline__  ~~strike~~  `code`
//	[text](https://address)   "- item" at the start of a line
//	\* \_ \~ \` \[ \] \( \) \- \\   a literal character
//
// Plain format sends the text exactly as typed. The same function builds the
// preview and the message, so what is previewed is what is sent. Anything
// unclear is an error, never a guess: an unclosed mark, crossed marks, a bad
// address, text that is too long.
func Render(src string, f Format) (Rendered, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	src = strings.TrimSpace(src)
	if src == "" {
		return Rendered{}, &MarkupError{"empty_text", 0}
	}
	var r Rendered
	if f == Plain {
		var b strings.Builder
		for _, c := range src {
			writeEscaped(&b, c)
		}
		r = Rendered{b.String(), utf16Len(src)}
	} else {
		p := &parser{}
		out, vis, err := p.inline([]rune(src), 0, true)
		if err != nil {
			return Rendered{}, err
		}
		r = Rendered{out, vis}
	}
	if r.Len > MaxLen {
		return Rendered{}, &MarkupError{"too_long", 0}
	}
	return r, nil
}

func utf16Len(s string) int {
	n := 0
	for _, c := range s {
		n += runeLen(c)
	}
	return n
}

func runeLen(c rune) int {
	if c >= 0x10000 {
		return 2
	}
	return 1
}

func writeEscaped(b *strings.Builder, c rune) {
	switch c {
	case '&':
		b.WriteString("&amp;")
	case '<':
		b.WriteString("&lt;")
	case '>':
		b.WriteString("&gt;")
	default:
		b.WriteRune(c)
	}
}

type parser struct{}

type open struct {
	tag string
	pos int
	vis int // visible characters before the mark
}

func isEscapable(c rune) bool { return strings.ContainsRune(`\*_~`+"`"+`[]()-`, c) }

// inline renders rs. base is the position of rs[0] in the whole text, for
// error positions. top is false inside a link label (no list items, no links).
func (p *parser) inline(rs []rune, base int, top bool) (string, int, error) {
	var out strings.Builder
	var stack []open
	vis := 0
	i := 0
	toggle := func(tag string, n int) error {
		if len(stack) > 0 && stack[len(stack)-1].tag == tag {
			if vis == stack[len(stack)-1].vis {
				return &MarkupError{"empty_style", base + i}
			}
			stack = stack[:len(stack)-1]
			out.WriteString("</" + tag + ">")
			i += n
			return nil
		}
		for _, o := range stack {
			if o.tag == tag {
				return &MarkupError{"crossed", base + i}
			}
		}
		stack = append(stack, open{tag, base + i, vis})
		out.WriteString("<" + tag + ">")
		i += n
		return nil
	}
	next := func(k int) rune {
		if i+k < len(rs) {
			return rs[i+k]
		}
		return 0
	}
	for i < len(rs) {
		c := rs[i]
		switch {
		case c == '\\' && isEscapable(next(1)):
			writeEscaped(&out, rs[i+1])
			vis++
			i += 2
		case top && c == '-' && next(1) == ' ' && (i == 0 || rs[i-1] == '\n'):
			out.WriteString("• ")
			vis += 2
			i += 2
		case c == '`':
			j := i + 1
			for j < len(rs) && rs[j] != '`' {
				j++
			}
			if j == len(rs) {
				return "", 0, &MarkupError{"unclosed_code", base + i}
			}
			if j == i+1 {
				return "", 0, &MarkupError{"empty_style", base + i}
			}
			out.WriteString("<code>")
			for _, ch := range rs[i+1 : j] {
				writeEscaped(&out, ch)
				vis += runeLen(ch)
			}
			out.WriteString("</code>")
			i = j + 1
		case c == '*' && next(1) == '*':
			if err := toggle("b", 2); err != nil {
				return "", 0, err
			}
		case c == '*':
			if err := toggle("i", 1); err != nil {
				return "", 0, err
			}
		case c == '_' && next(1) == '_':
			if err := toggle("u", 2); err != nil {
				return "", 0, err
			}
		case c == '~' && next(1) == '~':
			if err := toggle("s", 2); err != nil {
				return "", 0, err
			}
		case c == '[' && top:
			if j, ok := linkLabelEnd(rs, i); ok {
				k := j + 2
				for k < len(rs) && rs[k] != ')' {
					k++
				}
				if k == len(rs) {
					return "", 0, &MarkupError{"bad_link", base + i}
				}
				addr, err := ValidateURL(string(rs[j+2 : k]))
				if err != nil {
					return "", 0, &MarkupError{"bad_url", base + i}
				}
				label, lv, err := p.inline(rs[i+1:j], base+i+1, false)
				if err != nil {
					return "", 0, err
				}
				if lv == 0 {
					return "", 0, &MarkupError{"empty_label", base + i}
				}
				out.WriteString(`<a href="` + html.EscapeString(addr) + `">` + label + "</a>")
				vis += lv
				i = k + 1
				break
			}
			out.WriteRune(c)
			vis++
			i++
		default:
			writeEscaped(&out, c)
			vis += runeLen(c)
			i++
		}
	}
	if len(stack) > 0 {
		return "", 0, &MarkupError{"unclosed", stack[len(stack)-1].pos}
	}
	return out.String(), vis, nil
}

// linkLabelEnd finds the "]" of "[label](" that starts at rs[i] == '['. Not
// a link (so '[' is plain text) unless the first unescaped ']' is directly
// followed by '(' with no other '[' in between.
func linkLabelEnd(rs []rune, i int) (int, bool) {
	for j := i + 1; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '[':
			return 0, false
		case ']':
			return j, j+1 < len(rs) && rs[j+1] == '('
		}
	}
	return 0, false
}

// ValidateURL accepts an http or https address with a host, without spaces
// or control characters, no longer than 2048, and without a user name or
// password (those make a link look like it goes somewhere else).
func ValidateURL(raw string) (string, error) {
	if raw == "" || len(raw) > maxURL {
		return "", fmt.Errorf("bad address length")
	}
	for _, c := range raw {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return "", fmt.Errorf("space in address")
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return "", fmt.Errorf("not an http(s) address")
	}
	return raw, nil
}

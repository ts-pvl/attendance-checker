package broadcast

import (
	"errors"
	"strings"
	"testing"
)

// Expected values are written by hand from the syntax in SPEC-02 §7:
// **bold** *italic* __underline__ ~~strike~~ `code` [text](url) "- item".
func TestRenderMarkdown(t *testing.T) {
	cases := []struct {
		name, src, html string
		vis             int // visible characters, as Telegram counts them
	}{
		{"plain words", "Hello", "Hello", 5},
		{"bold", "a **b** c", "a <b>b</b> c", 5},
		{"italic", "a *b* c", "a <i>b</i> c", 5},
		{"underline", "__u__", "<u>u</u>", 1},
		{"strike", "~~s~~", "<s>s</s>", 1},
		{"code", "x `a<b` y", "x <code>a&lt;b</code> y", 7},
		{"nested", "**a *b* c**", "<b>a <i>b</i> c</b>", 5},
		{"bold in underline", "__**x**__", "<u><b>x</b></u>", 1},
		{"link", "see [the site](https://example.com/a?b=1&c=2) now", `see <a href="https://example.com/a?b=1&amp;c=2">the site</a> now`, 16},
		{"link with a styled label", "[**go**](http://example.org)", `<a href="http://example.org"><b>go</b></a>`, 2},
		{"escapes html", "1 < 2 & 3 > 2", "1 &lt; 2 &amp; 3 &gt; 2", 13},
		{"backslash escapes", `2 \* 3 \_\_ \[x\]`, "2 * 3 __ [x]", 12},
		{"single underscore is text", "snake_case_name", "snake_case_name", 15},
		{"single tilde is text", "~5 min", "~5 min", 6},
		{"brackets that are not a link", "see [1] and (2)", "see [1] and (2)", 15},
		{"list", "Bring:\n- a pen\n- a book", "Bring:\n• a pen\n• a book", 23},
		{"dash inside a line is not a list", "a - b", "a - b", 5},
		{"line breaks kept, CRLF normalised", "a\r\nb", "a\nb", 3},
		{"surrounding space trimmed", "  hi \n", "hi", 2},
		{"emoji counts as two", "hi 😀", "hi 😀", 5},
		{"bold over lines", "**a\nb**", "<b>a\nb</b>", 3},
		{"Cyrillic", "**Привет**, мир", "<b>Привет</b>, мир", 11},
	}
	for _, c := range cases {
		got, err := Render(c.src, Markdown)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.HTML != c.html || got.Len != c.vis {
			t.Errorf("%s:\n  src  %q\n  got  %q (%d)\n  want %q (%d)", c.name, c.src, got.HTML, got.Len, c.html, c.vis)
		}
	}
}

func TestRenderPlainIsNotInterpreted(t *testing.T) {
	got, err := Render("**not bold** <b> & [x](https://a.b) - item", Plain)
	if err != nil {
		t.Fatal(err)
	}
	want := "**not bold** &lt;b&gt; &amp; [x](https://a.b) - item"
	if got.HTML != want || got.Len != 42 {
		t.Errorf("plain: %q (%d), want %q (42)", got.HTML, got.Len, want)
	}
}

func TestRenderErrors(t *testing.T) {
	cases := []struct {
		name, src, key string
		pos            int // rune position of the problem
	}{
		{"empty", "  \n ", "empty_text", 0},
		{"unclosed bold", "a **b", "unclosed", 2},
		{"unclosed italic", "x *y", "unclosed", 2},
		{"unclosed underline", "__u", "unclosed", 0},
		{"stray star with spaces", "2 * 3", "unclosed", 2},
		{"crossed", "**a *b** c*", "crossed", 6},
		{"empty style", "a **** b", "empty_style", 4},
		{"unclosed code", "a `b", "unclosed_code", 2},
		{"empty code", "a `` b", "empty_style", 2},
		{"link without closing paren", "[a](https://x.y", "bad_link", 0},
		{"empty label", "[](https://x.y)", "empty_label", 0},
		{"javascript url", "[a](javascript:alert(1))", "bad_url", 0},
		{"tg url", "[a](tg://resolve?domain=x)", "bad_url", 0},
		{"no scheme", "[a](example.com)", "bad_url", 0},
		{"no host", "[a](https://)", "bad_url", 0},
		{"credentials in url", "[a](https://user:pw@example.com)", "bad_url", 0},
		{"space in url", "[a](https://a.b/c d)", "bad_url", 0},
		{"error after a multi-byte letter", "Привет **мир", "unclosed", 7},
	}
	for _, c := range cases {
		_, err := Render(c.src, Markdown)
		var me *MarkupError
		if !errors.As(err, &me) {
			t.Errorf("%s: err = %v, want a MarkupError", c.name, err)
			continue
		}
		if me.Key != c.key || me.Pos != c.pos {
			t.Errorf("%s: %s at %d, want %s at %d", c.name, me.Key, me.Pos, c.key, c.pos)
		}
	}
}

func TestRenderLimit(t *testing.T) {
	ok := strings.Repeat("a", 4096)
	if r, err := Render(ok, Markdown); err != nil || r.Len != 4096 {
		t.Errorf("4096 characters: %v (%d)", err, r.Len)
	}
	var me *MarkupError
	if _, err := Render(ok+"a", Markdown); !errors.As(err, &me) || me.Key != "too_long" {
		t.Errorf("4097 characters: %v", err)
	}
	// The tags do not count, only what the reader sees: 4096 letters in bold.
	if r, err := Render("**"+ok+"**", Markdown); err != nil || r.Len != 4096 {
		t.Errorf("4096 visible with tags: %v (%d)", err, r.Len)
	}
	// An emoji is two UTF-16 units: 2048 of them fit, 2049 do not.
	if _, err := Render(strings.Repeat("😀", 2048), Plain); err != nil {
		t.Errorf("2048 emoji: %v", err)
	}
	if _, err := Render(strings.Repeat("😀", 2049), Plain); !errors.As(err, &me) || me.Key != "too_long" {
		t.Errorf("2049 emoji: %v", err)
	}
	// A link's address does not count either: three links of about 2000
	// characters of address are 6000 characters of source but 3 visible.
	one := "[x](https://example.com/" + strings.Repeat("p", 2000) + ")"
	if r, err := Render(one+one+one, Markdown); err != nil || r.Len != 3 {
		t.Errorf("long addresses: %v (%d)", err, r.Len)
	}
}

// Whatever the input, the output holds only the five tags we allow and every
// '<' that is not one of them is escaped.
func FuzzRender(f *testing.F) {
	for _, s := range []string{"**a**", "[a](https://b.c)", "`x`", "a <script>", "__*~~", `\`, "- x\n- y", "[[a](b)](c)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := Render(s, Markdown)
		if err != nil {
			return
		}
		rest := r.HTML
		for _, tag := range []string{"<b>", "</b>", "<i>", "</i>", "<u>", "</u>", "<s>", "</s>", "<code>", "</code>", "</a>"} {
			rest = strings.ReplaceAll(rest, tag, "")
		}
		for strings.Contains(rest, `<a href="`) {
			i := strings.Index(rest, `<a href="`)
			j := strings.Index(rest[i+9:], `">`)
			if j < 0 {
				t.Fatalf("unterminated link tag in %q", r.HTML)
			}
			if strings.ContainsAny(rest[i+9:i+9+j], `"<>`) {
				t.Fatalf("raw character in an address: %q", r.HTML)
			}
			rest = rest[:i] + rest[i+9+j+2:]
		}
		if strings.ContainsAny(rest, "<>") {
			t.Fatalf("raw angle bracket in %q (from %q)", r.HTML, s)
		}
		if r.Len > MaxLen {
			t.Fatalf("too long accepted: %d", r.Len)
		}
	})
}

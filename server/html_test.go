package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestHTMLHasTranslatableText(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"<p>Hello</p>", true},
		{"<p>123</p>", false},
		{"<br/><hr/>", false},
		{"&amp;", false},
		{"", false},
		{"a &lt; b", true},
	}
	for _, tt := range tests {
		if got := htmlHasTranslatableText(tt.in); got != tt.want {
			t.Errorf("htmlHasTranslatableText(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestHTMLToText(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		// Block boundaries become newlines; words never concatenate.
		{"<p>Hello</p><p>World</p>", "Hello\nWorld"},
		{"a<br/>b", "a\nb"},
		{"<ul><li>a</li><li>b</li></ul>", "a\nb"},
		// Entities are decoded by the parser.
		{"<p>a &amp; b &lt; c</p>", "a & b < c"},
		// Tags and attributes are decoration and vanish.
		{`<a href="https://example.com/x" class="x">Link</a> ok`, "Link ok"},
		{"Hello <img src=\"/emoji/smile.png\" alt=\":smile:\"/> world", "Hello  world"},
		// Hashtag/mention sigils are kept as part of the sentence: the
		// model is trained on real web content and translates them
		// along with the text ("@user" stays a mention).
		{`Hello <a href="https://example.com/tags/x" class="mention hashtag" rel="tag">#<span>I am Tony</span></a>`, "Hello #I am Tony"},
		{"Hello #I am Tony", "Hello #I am Tony"},
		{`<span class="h-card"><a href="https://x/@u" class="u-url mention">@<span>u</span></a></span> hi`, "@u hi"},
		{"#leading and @mid sigils", "#leading and @mid sigils"},
		// Sigils inside a word (C#, email) are plain text either way.
		{"C# and user@example.com stay", "C# and user@example.com stay"},
		// Script/style contents are not text.
		{"<script>alert(1)</script>ok", "ok"},
		{"<style>a{color:red}</style>ok", "ok"},
		{"plain text", "plain text"},
	}
	for _, tt := range tests {
		if got := htmlToText(tt.in); got != tt.want {
			t.Errorf("htmlToText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCleanHTML(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		// Script/style elements vanish with their contents.
		{"<script>alert(1)</script>ok", "ok"},
		{"<style>a{color:red}</style>ok", "ok"},
		// Event-handler attributes and javascript: URLs are dropped;
		// every other attribute stays.
		{`<a href="https://x/" onclick="evil()">L</a>`, `<a href="https://x/">L</a>`},
		{`<a href="javascript:evil()">L</a>`, `<a>L</a>`},
		{`<a href="JaVaScRiPt:evil()">L</a>`, `<a>L</a>`},
		// Browsers ignore whitespace and control characters inside URL
		// schemes, so a javascript: URL must be caught with them, too.
		{"<a href=\"java\t script:evil()\">L</a>", "<a>L</a>"},
		// Entities round-trip through the parser/renderer.
		{"<p>a &amp; b &lt; c</p>", "<p>a &amp; b &lt; c</p>"},
		// The tag structure and the sigils survive untouched.
		{`<p>Hello <strong>world</strong></p>`, `<p>Hello <strong>world</strong></p>`},
		{`<a href="https://example.com/tags/x" rel="tag">#<span>IoT</span></a>`, `<a href="https://example.com/tags/x" rel="tag">#<span>IoT</span></a>`},
		// Void elements are normalized to self-closing form.
		{"a<br>b", "a<br/>b"},
		{"plain text", "plain text"},
	}
	for _, tt := range tests {
		if got := cleanHTML(tt.in); got != tt.want {
			t.Errorf("cleanHTML(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestValidateTranslatedHTML(t *testing.T) {
	tests := []struct {
		cleaned string
		output  string
		want    bool
	}{
		// Matching element multisets with translated text: adopt.
		{`<p>Hello <strong>world</strong></p>`, `<p>こんにちは、<strong>世界</strong></p>`, true},
		// Plain text in, plain text out: nothing to mismatch.
		{"Hello", "こんにちは", true},
		// A dropped tag rejects.
		{`<p>Hello <strong>world</strong></p>`, `<p>こんにちは、世界</p>`, false},
		// An added tag rejects.
		{`<p>Hello</p>`, `<p>こんにちは<strong>。</strong></p>`, false},
		// A replaced tag rejects.
		{`<p>Hello <strong>world</strong></p>`, `<p>こんにちは、<em>世界</em></p>`, false},
		// A changed count of the same tag rejects (one <br> became two).
		{"a<br>b", "あ<br/>い<br/>う", false},
		// Dangerous content rejects even with a matching multiset.
		{`<p>Hello</p>`, `<p onclick="evil()">こんにちは</p>`, false},
		{`<p>Hello</p>`, `<p><script>alert(1)</script>こんにちは</p>`, false},
		{`<a href="https://x/">L</a>`, `<a href="javascript:evil()">リンク</a>`, false},
	}
	for _, tt := range tests {
		cleaned := cleanHTML(tt.cleaned)
		if got := validateTranslatedHTML(cleaned, tt.output); got != tt.want {
			t.Errorf("validateTranslatedHTML(%q, %q) = %v, want %v", cleaned, tt.output, got, tt.want)
		}
	}
}

func TestTranslateHTML(t *testing.T) {
	var sent []string
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	s := &server{cfg: testConfig(), llama: mock}

	out, err := s.translateHTML(context.Background(),
		"<p>Hello &amp; bye</p><br/>123", "en", "ja")
	if err != nil {
		t.Fatalf("translateHTML() error: %v", err)
	}
	// The whole fragment goes to the model as one plain-text unit: tags
	// dropped, entities decoded, block boundaries as newlines. Even the
	// digit-only run is part of the single text, so the sentence context
	// is never fragmented.
	want := "Hello & bye\n\n123"
	if len(sent) != 1 || sent[0] != want {
		t.Errorf("model input = %v, want exactly one call with %q", sent, want)
	}
	// On the way out the text is HTML again: line breaks restored as
	// <br> and text nodes escaped, so <br> is the only markup.
	if out != "ja: Hello &amp; bye<br><br>123" {
		t.Errorf("translateHTML() = %q, want %q", out, "ja: Hello &amp; bye<br><br>123")
	}
}

// TestTranslateHTMLKeepsDecoration covers the Mastodon shape: hashtag
// and mention links carry #/@ sigils and spans, and all of it now
// reaches the model as part of the flattened sentence, so the model can
// translate "#..." / "@..." as living entities of the text.
func TestTranslateHTMLKeepsDecoration(t *testing.T) {
	var sent []string
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	s := &server{cfg: testConfig(), llama: mock}

	in := `<p>Hello <span class="h-card"><a href="https://example.com/@tony" class="u-url mention">@<span>tony</span></a></span>, welcome to <a href="https://example.com/tags/iot" class="mention hashtag" rel="tag">#<span>I am Tony</span></a></p>`
	out, err := s.translateHTML(context.Background(), in, "en", "ja")
	if err != nil {
		t.Fatalf("translateHTML() error: %v", err)
	}
	want := "Hello @tony, welcome to #I am Tony"
	if len(sent) != 1 || sent[0] != want {
		t.Errorf("model input = %v, want exactly one call with %q", sent, want)
	}
	if out != "ja: "+want {
		t.Errorf("translateHTML() = %q, want %q", out, "ja: "+want)
	}
}

// TestTranslatePlainTextKeepsDecoration covers format=text input: the
// sigils are part of the sentence and reach the model as-is, including
// the ones inside a word (email, C#).
func TestTranslatePlainTextKeepsDecoration(t *testing.T) {
	var sent []string
	ts := newTestServer(t, nil, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	_, _, body := postJSON(t, ts.URL+"/translate", "application/json",
		`{"q":["Hello #I am Tony","ping @tony now","C# and user@example.com"],"source":"en","target":"ja"}`)
	want := []string{"Hello #I am Tony", "ping @tony now", "C# and user@example.com"}
	for i, w := range want {
		if body["translatedText"].([]any)[i] != "ja: "+w {
			t.Errorf("translatedText[%d] = %v, want %q", i, body["translatedText"].([]any)[i], "ja: "+w)
		}
	}
	if len(sent) != 3 {
		t.Fatalf("model calls = %d, want 3", len(sent))
	}
	for i, w := range want {
		if sent[i] != w {
			t.Errorf("model input[%d] = %q, want %q", i, sent[i], w)
		}
	}
}

func TestTranslateHTMLUpstreamError(t *testing.T) {
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		return http.StatusServiceUnavailable, chatErrorJSON("boom")
	})
	s := &server{cfg: testConfig(), llama: mock}
	if _, err := s.translateHTML(context.Background(), "<p>Hello</p>", "en", "ja"); err == nil {
		t.Fatal("translateHTML() succeeded, want an error")
	} else if !strings.Contains(err.Error(), "boom") {
		t.Errorf("error = %v, want it to wrap the upstream error", err)
	}
}

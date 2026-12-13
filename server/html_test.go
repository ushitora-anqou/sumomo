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

// TestPrepareHTML covers the pipeline construction: the flattened text
// becomes the reference context, and when attaching it would crowd out
// the generation budget the context is dropped instead.
func TestPrepareHTML(t *testing.T) {
	s := &server{cfg: testConfig()}

	p := s.prepareHTML("<p>Hello <strong>world</strong></p>")
	if p.cleaned != "<p>Hello <strong>world</strong></p>" {
		t.Errorf("cleaned = %q, want the markup untouched", p.cleaned)
	}
	if p.flat != "Hello world" {
		t.Errorf("flat = %q, want %q", p.flat, "Hello world")
	}
	if p.context != p.flat {
		t.Errorf("context = %q, want the flat text as context", p.context)
	}
	if p.maxTokens != s.maxTokensFor(p.cleaned, p.flat) {
		t.Errorf("maxTokens = %d, want %d", p.maxTokens, s.maxTokensFor(p.cleaned, p.flat))
	}

	// A big fragment in a small context window: attaching the flat text
	// as context would eat the generation budget, so it is dropped and
	// the budget matches the markup-only one.
	tiny := &server{cfg: &config{maxTokens: 512, nCtx: 1024}}
	long := "<p>" + strings.Repeat("x", 600) + "</p>"
	p = tiny.prepareHTML(long)
	if p.context != "" {
		t.Errorf("context = %q, want it dropped for a crowded budget", p.context)
	}
	if p.maxTokens != tiny.maxTokensFor(p.cleaned) {
		t.Errorf("maxTokens = %d, want %d (markup-only budget)", p.maxTokens, tiny.maxTokensFor(p.cleaned))
	}

	// An unparseable fragment forces the flat-text fallback: cleaned is
	// empty but the flat text still carries the content.
	p = s.prepareHTML("plain text, no markup")
	if p.cleaned == "" {
		t.Errorf("cleanHTML of plain text = %q, want a non-empty passthrough", p.cleaned)
	}
	if p.flat != "plain text, no markup" {
		t.Errorf("flat = %q, want the plain text", p.flat)
	}
}

func TestTranslateHTML(t *testing.T) {
	var sent []string
	var sys string
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		sys = p.System
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	s := &server{cfg: testConfig(), llama: mock}

	out, kept, err := s.translateHTML(context.Background(),
		"<p>Hello &amp; bye</p><br/>123", "en", "ja")
	if err != nil {
		t.Fatalf("translateHTML() error: %v", err)
	}
	// The cleaned markup goes to the model as the user message, tags
	// and all; the flattened text rides along as reference context in
	// the system message after the --- separator.
	want := "<p>Hello &amp; bye</p><br/>123"
	if len(sent) != 1 || sent[0] != want {
		t.Errorf("model input = %v, want exactly one call with %q", sent, want)
	}
	if !strings.Contains(sys, "---\nHello & bye\n\n123") {
		t.Errorf("system = %q, want the flattened text as context after ---", sys)
	}
	// The echo mock preserves the element multiset (p, br), so the
	// tag-preserving output is adopted verbatim.
	if !kept {
		t.Error("translateHTML() did not keep tags, want adoption of the tag-preserving output")
	}
	if out != "ja: "+want {
		t.Errorf("translateHTML() = %q, want %q", out, "ja: "+want)
	}
}

// TestTranslateHTMLKeepsDecoration covers the Mastodon shape: hashtag
// and mention links carry #/@ sigils, spans and hrefs, and all of it
// reaches the model as part of the markup, so the translated output
// keeps the links working with the sigils attached.
func TestTranslateHTMLKeepsDecoration(t *testing.T) {
	var sent []string
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	s := &server{cfg: testConfig(), llama: mock}

	in := `<p>Hello <span class="h-card"><a href="https://example.com/@tony" class="u-url mention">@<span>tony</span></a></span>, welcome to <a href="https://example.com/tags/iot" class="mention hashtag" rel="tag">#<span>I am Tony</span></a></p>`
	out, kept, err := s.translateHTML(context.Background(), in, "en", "ja")
	if err != nil {
		t.Fatalf("translateHTML() error: %v", err)
	}
	// The markup reaches the model intact: tags, attributes and the
	// #/@ sigils are part of the input the model translates. The
	// parser/renderer normalizes attribute order (alphabetical) and void
	// elements (<br> → <br/>), which is harmless for the model.
	want := `<p>Hello <span class="h-card"><a class="u-url mention" href="https://example.com/@tony">@<span>tony</span></a></span>, welcome to <a class="mention hashtag" href="https://example.com/tags/iot" rel="tag">#<span>I am Tony</span></a></p>`
	if len(sent) != 1 || sent[0] != want {
		t.Errorf("model input = %v, want exactly one call with %q", sent, want)
	}
	if !kept {
		t.Error("translateHTML() did not keep tags, want adoption of the tag-preserving output")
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
	if _, _, err := s.translateHTML(context.Background(), "<p>Hello</p>", "en", "ja"); err == nil {
		t.Fatal("translateHTML() succeeded, want an error")
	} else if !strings.Contains(err.Error(), "boom") {
		t.Errorf("error = %v, want it to wrap the upstream error", err)
	}
}

// TestTranslateHTMLFallback covers a model output that breaks the
// markup: the first (tag-preserving) attempt is discarded and the
// flattened text is retranslated on the legacy path, without reference
// context, with line breaks restored as <br>.
func TestTranslateHTMLFallback(t *testing.T) {
	var sent []string
	var sys []string
	mock := newMockLlama(t, func(p chatProbe) (int, string) {
		sent = append(sent, p.User)
		sys = append(sys, p.System)
		// First call breaks the markup (drops the <strong>); second
		// call echoes whatever plain text it gets.
		if strings.Contains(p.User, "<strong>") {
			return http.StatusOK, chatCompletionJSON("<p>こんにちは</p>")
		}
		return http.StatusOK, chatCompletionJSON("ja: " + p.User)
	})
	s := &server{cfg: testConfig(), llama: mock}

	out, kept, err := s.translateHTML(context.Background(),
		"<p>Hello <strong>world</strong></p>", "en", "ja")
	if err != nil {
		t.Fatalf("translateHTML() error: %v", err)
	}
	if kept {
		t.Error("kept = true, want a fallback to the flat-text path")
	}
	if len(sent) != 2 || sent[0] != "<p>Hello <strong>world</strong></p>" || sent[1] != "Hello world" {
		t.Errorf("model inputs = %v, want the markup first and the flattened text second", sent)
	}
	// The fallback call carries no reference context: its system message
	// is the classic form, byte-identical to buildSystemMessage(…, "").
	if want := buildSystemMessage("en", "ja", ""); sys[1] != want {
		t.Errorf("fallback system = %q, want the classic form %q", sys[1], want)
	}
	if out != "ja: Hello world" {
		t.Errorf("translateHTML() = %q, want %q", out, "ja: Hello world")
	}
}

// TestTranslateHTMLRejectsDangerousOutput covers model outputs that
// match the element multiset but carry unsafe content: they are never
// adopted, and the flat-text fallback runs instead.
func TestTranslateHTMLRejectsDangerousOutput(t *testing.T) {
	tests := []string{
		`<p onclick="evil()">こんにちは</p>`,
		`<p><script>alert(1)</script>こんにちは</p>`,
		`<a href="javascript:evil()">こんにちは</a>`,
	}
	for _, bad := range tests {
		var calls int
		mock := newMockLlama(t, func(p chatProbe) (int, string) {
			calls++
			if calls == 1 {
				return http.StatusOK, chatCompletionJSON(bad)
			}
			return http.StatusOK, chatCompletionJSON("ja: " + p.User)
		})
		s := &server{cfg: testConfig(), llama: mock}
		in := `<p>Hello</p>`
		if strings.HasPrefix(bad, "<a ") {
			in = `<a href="https://example.com/">Hello</a>`
		}
		out, kept, err := s.translateHTML(context.Background(), in, "en", "ja")
		if err != nil {
			t.Fatalf("translateHTML(%q) error: %v", bad, err)
		}
		if kept {
			t.Errorf("kept = true for %q, want the dangerous output rejected", bad)
		}
		if calls != 2 {
			t.Errorf("model calls = %d for %q, want a fallback call", calls, bad)
		}
		if strings.Contains(out, "onclick") || strings.Contains(out, "script") || strings.Contains(out, "javascript:") {
			t.Errorf("translateHTML(%q) = %q, want the dangerous content gone", bad, out)
		}
	}
}

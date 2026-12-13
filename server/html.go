package main

import (
	"context"
	"maps"
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// blockTags are elements whose closing edge becomes a newline when an
// HTML fragment is flattened to text, so words from separate blocks
// (e.g. two <p> paragraphs) never concatenate into one.
var blockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true,
	"dd": true, "div": true, "dl": true, "dt": true, "figcaption": true,
	"figure": true, "footer": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "header": true, "hr": true,
	"li": true, "main": true, "nav": true, "ol": true, "p": true,
	"pre": true, "section": true, "table": true, "tbody": true,
	"thead": true, "tr": true, "ul": true,
}

// parseFragment parses an HTML fragment under a div context. The parser
// recovers from any input, so ok is false only in pathological cases.
func parseFragment(fragment string) ([]*xhtml.Node, bool) {
	nodes, err := xhtml.ParseFragment(strings.NewReader(fragment), &xhtml.Node{
		Type:     xhtml.ElementNode,
		DataAtom: atom.Div,
		Data:     "div",
	})
	if err != nil {
		return nil, false
	}
	return nodes, true
}

// htmlToText flattens an HTML fragment to plain text for translation.
// All markup — the tags, links, emoji images — is dropped: block
// boundaries become newlines. Hashtag/mention sigils and the rest of the
// text are kept as-is: the translation model is trained on real web
// content and handles them as part of the sentence, so `<p>Hello
// <a …>#<span>I am Tony</span></a></p>` yields "Hello #I am Tony".
func htmlToText(fragment string) string {
	nodes, ok := parseFragment(fragment)
	if !ok {
		// The parser recovers from any input and virtually never fails;
		// this is just safety so a broken fragment still translates.
		return strings.TrimSpace(fragment)
	}
	var b strings.Builder
	for _, n := range nodes {
		writeText(&b, n)
	}
	return strings.TrimSpace(b.String())
}

// writeText appends the text content of n: text nodes verbatim (Node.Data
// is already entity-decoded), <br> as a newline, a newline after block
// elements, and nothing at all for script/style.
func writeText(b *strings.Builder, n *xhtml.Node) {
	switch n.Type {
	case xhtml.TextNode:
		b.WriteString(n.Data)
	case xhtml.ElementNode:
		if n.DataAtom == atom.Br {
			b.WriteString("\n")
			return
		}
		if n.DataAtom == atom.Script || n.DataAtom == atom.Style {
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			writeText(b, c)
		}
		if blockTags[n.Data] {
			b.WriteString("\n")
		}
	}
}

// htmlHasTranslatableText reports whether the fragment contains any
// translatable content (letters) once flattened to text.
func htmlHasTranslatableText(fragment string) bool {
	return translatable(htmlToText(fragment))
}

// cleanHTML parses an HTML fragment, removes what must never reach the
// model — script/style elements with their contents, event-handler
// (on*) attributes and javascript: URLs — and re-renders the markup so
// entities round-trip. Everything else, hashtag/mention sigils and
// links included, is kept as-is: the model is trained on real web pages
// and translates the markup while preserving the tag structure. It
// returns "" when the fragment cannot be parsed.
func cleanHTML(fragment string) string {
	nodes, ok := parseFragment(fragment)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, n := range nodes {
		if !cleanNode(n) {
			continue
		}
		if err := xhtml.Render(&b, n); err != nil {
			return ""
		}
	}
	return b.String()
}

// cleanNode cleans n in place and reports whether to keep it. Text
// nodes are kept verbatim; script/style elements (and their subtrees)
// are dropped entirely.
func cleanNode(n *xhtml.Node) bool {
	switch n.Type {
	case xhtml.ElementNode:
		if n.DataAtom == atom.Script || n.DataAtom == atom.Style {
			return false
		}
		cleanAttrs(n)
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			if !cleanNode(c) {
				n.RemoveChild(c)
			}
			c = next
		}
		return true
	case xhtml.TextNode:
		return true
	default:
		return true
	}
}

// cleanAttrs drops event-handler attributes and javascript: URLs from
// an element.
func cleanAttrs(n *xhtml.Node) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if strings.HasPrefix(strings.ToLower(a.Key), "on") {
			continue
		}
		if isJavaScriptURL(a.Val) {
			continue
		}
		kept = append(kept, a)
	}
	n.Attr = kept
}

// isJavaScriptURL reports whether an attribute value is a javascript:
// URL. Entities are already decoded by the parser; strip whitespace and
// control characters (browsers ignore them inside schemes) and compare
// the prefix case-insensitively.
func isJavaScriptURL(value string) bool {
	compact := strings.Map(func(r rune) rune {
		if r <= 0x20 {
			return -1
		}
		return r
	}, strings.ToLower(value))
	return strings.HasPrefix(compact, "javascript:")
}

// countElements parses the fragment and returns the multiset of its
// element names (lowercased; the parser normalizes HTML element names
// but foreign elements may keep their case) plus the node list.
func countElements(fragment string) (map[string]int, []*xhtml.Node, bool) {
	nodes, ok := parseFragment(fragment)
	if !ok {
		return nil, nil, false
	}
	counts := map[string]int{}
	var walk func(n *xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			counts[strings.ToLower(n.Data)]++
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return counts, nodes, true
}

// hasDangerousElements reports whether the nodes contain a script/style
// element, an event-handler (on*) attribute, or a javascript: URL in
// any attribute.
func hasDangerousElements(nodes []*xhtml.Node) bool {
	var walk func(n *xhtml.Node) bool
	walk = func(n *xhtml.Node) bool {
		if n.Type == xhtml.ElementNode {
			if n.DataAtom == atom.Script || n.DataAtom == atom.Style {
				return true
			}
			for _, a := range n.Attr {
				if strings.HasPrefix(strings.ToLower(a.Key), "on") {
					return true
				}
				if isJavaScriptURL(a.Val) {
					return true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if walk(c) {
				return true
			}
		}
		return false
	}
	for _, n := range nodes {
		if walk(n) {
			return true
		}
	}
	return false
}

// validateTranslatedHTML reports whether the model output can be
// adopted as tag-preserving markup:
//  1. it parses,
//  2. its element-name multiset matches the cleaned input (dropped,
//     added or replaced tags all mismatch),
//  3. it contains no dangerous elements or attributes.
func validateTranslatedHTML(cleaned, output string) bool {
	want, _, ok := countElements(cleaned)
	if !ok {
		return false
	}
	got, nodes, ok := countElements(output)
	if !ok {
		return false
	}
	if !maps.Equal(want, got) {
		return false
	}
	return !hasDangerousElements(nodes)
}

// translateHTML translates an HTML-formatted text by first stripping all
// decoration: the fragment is flattened to one plain text (tags removed,
// block boundaries becoming newlines, hashtag/mention sigils dropped)
// which is then translated as a whole. Splitting at tags, as
// LibreTranslate does, fragments sentences that span markup ("Hello",
// "#", "I am Tony" instead of "Hello I am Tony") and hurts accuracy;
// translating one unit keeps the full sentence intact for the model.
// The model preserves the input line structure, so line breaks come
// back out as <br> — the one piece of markup worth restoring, since
// Mastodon renders translatedText as HTML where a plain newline
// collapses to a space.
func (s *server) translateHTML(ctx context.Context, fragment, srcPlamo, tgtPlamo string) (string, error) {
	text := htmlToText(fragment)
	out, err := s.llama.complete(ctx, text, srcPlamo, tgtPlamo, "", 0.0, s.maxTokensFor(text))
	if err != nil {
		return "", err
	}
	return textToHTML(out), nil
}

// textToHTML turns a translated plain text back into an HTML fragment:
// each line break becomes a <br> and everything else is escaped, so the
// only markup in the output is the line breaks themselves.
func textToHTML(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = xhtml.EscapeString(l)
	}
	return strings.Join(lines, "<br>")
}

// appendTranslationSuffix appends the configured suffix (e.g. "(translated
// by PLaMo)", set with --translation-suffix) after a space, marking the
// text as machine translation. For HTML-formatted output the suffix is
// entity-escaped so it renders as literal text; an empty suffix leaves the
// text unchanged. Texts that were not actually translated (pass-through of
// digits, punctuation, ...) never reach this function.
func (s *server) appendTranslationSuffix(text, format string) string {
	if s.cfg.translationSuffix == "" {
		return text
	}
	suffix := " " + s.cfg.translationSuffix
	if format == "html" {
		suffix = xhtml.EscapeString(suffix)
	}
	return text + suffix
}

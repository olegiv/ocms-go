// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package security

import (
	"html"
	"strings"
	"testing"
)

func TestPageHTMLStripsAttributeDrivenCode(t *testing.T) {
	const raw = `<p hx-post="/test" HX-TRIGGER="load" data-hx-get="/test" hx-nonce="forged" x-data="state" x-init="start()" @click="run()" :class="visible" onclick="run()">Visible</p>`
	saved, _ := NormalizePageHTMLForStorage(raw, true)
	for phase, result := range map[string]string{"storage": saved, "render": SanitizePageHTML(raw)} {
		if result != "<p>Visible</p>" {
			t.Errorf("%s: attribute-driven code survived: %s", phase, result)
		}
	}
}

func TestPageHTMLPreservesImageAltText(t *testing.T) {
	for _, alt := range []string{
		"Workflow diagram: AI draft, editorial review, then human publication.",
		"Схема: черновик ИИ → редакционная проверка → публикация человеком.",
		"Ablauf: KI-Entwurf → Prüfung & Veröffentlichung durch einen Menschen.",
		`A "quoted" label <with brackets>`,
		"", // A deliberately decorative image still needs an empty alt.
	} {
		t.Run(alt, func(t *testing.T) {
			attr := `alt="` + html.EscapeString(alt) + `"`
			got := SanitizePageHTML(`<img src="/uploads/test.png" ` + attr + ` onerror="alert(1)">`)
			if !strings.Contains(got, attr) || strings.Contains(got, "onerror") {
				t.Fatalf("image description lost or handler retained: %s", got)
			}
			if twice := SanitizePageHTML(got); twice != got {
				t.Fatalf("render sanitization changed the saved image: %s", twice)
			}
		})
	}
}

func TestJavascriptURIPattern(t *testing.T) {
	tests := []struct {
		name  string
		input string
		match bool
	}{
		// Basic attribute-context matches
		{"plain js URI", `href="javascript:alert(1)"`, true},
		{"single quotes", `href='javascript:alert(1)'`, true},
		{"no quotes", `href=javascript:alert(1)`, true},
		{"spaces before js", `href="  javascript:alert(1)"`, true},
		{"case insensitive", `href="JavaScript:alert(1)"`, true},
		{"JAVASCRIPT upper", `href="JAVASCRIPT:alert(1)"`, true},

		// Hex entity bypasses
		{"hex tab &#x09;", `href="&#x09;javascript:alert(1)"`, true},
		{"hex LF &#x0A;", `href="&#x0A;javascript:alert(1)"`, true},
		{"hex VT &#x0B;", `href="&#x0B;javascript:alert(1)"`, true},
		{"hex FF &#x0C;", `href="&#x0C;javascript:alert(1)"`, true},
		{"hex CR &#x0D;", `href="&#x0D;javascript:alert(1)"`, true},
		{"hex space &#x20;", `href="&#x20;javascript:alert(1)"`, true},
		{"uppercase X &#X09;", `href="&#X09;javascript:alert(1)"`, true},
		{"leading zeros &#x00000009;", `href="&#x00000009;javascript:alert(1)"`, true},

		// Decimal entity bypasses
		{"decimal tab &#9;", `href="&#9;javascript:alert(1)"`, true},
		{"decimal LF &#10;", `href="&#10;javascript:alert(1)"`, true},
		{"decimal VT &#11;", `href="&#11;javascript:alert(1)"`, true},
		{"decimal FF &#12;", `href="&#12;javascript:alert(1)"`, true},
		{"decimal CR &#13;", `href="&#13;javascript:alert(1)"`, true},
		{"decimal space &#32;", `href="&#32;javascript:alert(1)"`, true},
		{"decimal leading zeros &#0009;", `href="&#0009;javascript:alert(1)"`, true},

		// Named entity bypasses
		{"named tab", `href="&tab;javascript:alert(1)"`, true},
		{"named newline", `href="&newline;javascript:alert(1)"`, true},
		{"named Tab mixed case", `href="&Tab;javascript:alert(1)"`, true},
		{"named NEWLINE upper", `href="&NEWLINE;javascript:alert(1)"`, true},

		// Semicolon-optional (legacy browser compat)
		{"hex no semicolon &#x09", `href="&#x09javascript:alert(1)"`, true},
		{"decimal no semicolon &#9", `href="&#9javascript:alert(1)"`, true},

		// Double-encoded entity prefix (&amp;)
		{"double-encoded hex", `href="&amp;#x09;javascript:alert(1)"`, true},
		{"double-encoded decimal", `href="&amp;#9;javascript:alert(1)"`, true},

		// Multiple chained entities
		{"chained hex entities", `href="&#x09;&#x0A;javascript:alert(1)"`, true},
		{"chained mixed entities", `href="&#9;&tab;javascript:alert(1)"`, true},

		// Literal whitespace bytes
		{"literal tab byte", "href=\"\tjavascript:alert(1)\"", true},
		{"literal LF byte", "href=\"\njavascript:alert(1)\"", true},
		{"literal FF byte", "href=\"\fjavascript:alert(1)\"", true},
		{"literal VT byte", "href=\"\x0bjavascript:alert(1)\"", true},

		// Non-matches (false positive checks)
		{"plain text mention", `<strong>JavaScript:</strong> a language`, false},
		{"paragraph text", `<p>JavaScript: the good parts</p>`, false},
		{"entity in text context", `<p>Use &#x09; for tabs in HTML</p>`, false},
		{"safe href", `href="https://example.com"`, false},
		{"double-encoded display", `&amp;amp;#x09;javascript:alert(1)`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := JavascriptURIPattern.MatchString(tt.input)
			if got != tt.match {
				t.Errorf("JavascriptURIPattern.MatchString(%q) = %v, want %v", tt.input, got, tt.match)
			}
		})
	}
}

func TestDetectSuspiciousHTMLTokens(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		expect []string
	}{
		{"script tag", `<p>Hello</p><script>alert(1)</script>`, []string{"<script"}},
		{"onerror attr", `<img onerror="alert(1)">`, []string{"on*="}},
		{"iframe tag", `<iframe src="evil.html">`, []string{"<iframe"}},
		{"javascript URI", `<a href="javascript:alert(1)">x</a>`, []string{"javascript:"}},
		{"entity bypass", `<a href="&#x09;javascript:alert(1)">x</a>`, []string{"javascript:"}},
		{"clean HTML", `<p>Hello <strong>world</strong></p>`, nil},
		{"multiple tokens", `<script>x</script><img onerror="y">`, []string{"<script", "on*="}},
		// Previously-missed inline event handlers (M-02): a fixed token list of
		// onerror=/onload= let these through; the structural pattern catches them.
		{"onfocus + autofocus", `<button autofocus onfocus=alert(1)>x</button>`, []string{"on*="}},
		{"onclick attr", `<div onclick="steal()">x</div>`, []string{"on*="}},
		{"onmouseover attr", `<span onmouseover=alert(1)>x</span>`, []string{"on*="}},
		{"ontoggle attr", `<details ontoggle=alert(1)>x</details>`, []string{"on*="}},
		{"slash-separated onload", `<svg/onload=alert(1)>`, []string{"<svg", "on*="}},
		// Newly-covered dangerous elements.
		{"object tag", `<object data="evil.swf">`, []string{"<object"}},
		{"embed tag", `<embed src="evil">`, []string{"<embed"}},
		{"base tag", `<base href="//evil">`, []string{"<base"}},
		{"iframe srcdoc", `<iframe srcdoc="&lt;script&gt;">`, []string{"<iframe", "srcdoc="}},
		// False-positive guard: "on = " in prose (not an attribute) is clean.
		{"prose on= not an attr", `<p>switch it on = off later</p>`, nil},
		// Quote-aware scan (Codex): a `>` inside a quoted attribute value must
		// not end the tag scan early and hide a later on* handler.
		{"quoted-gt evasion (double)", `<img alt=">" onerror=alert(1)>`, []string{"on*="}},
		{"quoted-gt evasion (single)", `<img alt='>' onerror=alert(1)>`, []string{"on*="}},
		// No-space-after-quote (Codex review round 2): a handler jammed directly
		// against a closing quote is a fresh attribute a browser executes, and
		// must still be caught.
		{"handler after double quote", `<img src="x"onerror=alert(1)>`, []string{"on*="}},
		{"handler after single quote", `<a href='/x'onmouseover=alert(1)>y</a>`, []string{"on*="}},
		{"handler after quoted title", `<div title="x"onload=alert(1)>y</div>`, []string{"on*="}},
		// Benign framework attributes that are NOT on<letter> handlers stay clean.
		{"htmx hx-on not a handler", `<button hx-on:click="x">y</button>`, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DetectSuspiciousHTMLTokens(tt.body)
			if len(got) != len(tt.expect) {
				t.Fatalf("DetectSuspiciousHTMLTokens() = %v, want %v", got, tt.expect)
			}
			for i, token := range tt.expect {
				if got[i] != token {
					t.Errorf("token[%d] = %q, want %q", i, got[i], token)
				}
			}
		})
	}
}

func TestSanitizePageHTML(t *testing.T) {
	raw := `<p>Hello</p><script>alert('x')</script><a href="javascript:alert(1)">x</a>`
	got := SanitizePageHTML(raw)

	if strings.Contains(got, "<script") {
		t.Fatalf("expected script tags removed, got %q", got)
	}
	if strings.Contains(strings.ToLower(got), "javascript:") {
		t.Fatalf("expected javascript URLs removed, got %q", got)
	}
	if !strings.Contains(got, "<p>Hello</p>") {
		t.Fatalf("expected safe paragraph preserved, got %q", got)
	}
}

// TestPageHTMLKeepsLinkTargetBlank checks "open in new tab" survives the page
// policy, always with rel="noopener", and that no other target value does.
// The page policy does not force nofollow (an author's reviewed link policy
// survives re-sanitizing), so noopener is added after sanitizing and allowed
// rel values are kept.
func TestPageHTMLKeepsLinkTargetBlank(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`<a href="https://example.com/x" target="_blank" rel="noopener noreferrer">ext</a>`, `<a href="https://example.com/x" target="_blank" rel="noopener noreferrer">ext</a>`},
		{`<a href="https://example.com/x" target="_blank" rel="nofollow">ext</a>`, `<a href="https://example.com/x" target="_blank" rel="nofollow noopener">ext</a>`},
		{`<a href="/local" target="_blank">local</a>`, `<a href="/local" target="_blank" rel="noopener">local</a>`},
		{`<a href="/local" target="_top">top</a>`, `<a href="/local">top</a>`},
		{`<a href="/local" target="evil">named</a>`, `<a href="/local">named</a>`},
		{`<p>No links here</p>`, `<p>No links here</p>`},
	} {
		if got := SanitizePageHTML(tc.in); got != tc.want {
			t.Errorf("SanitizePageHTML(%q)\n got %q\nwant %q", tc.in, got, tc.want)
		}
	}
}

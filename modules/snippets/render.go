// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package snippets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/olegiv/ocms-go/internal/middleware"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
)

const (
	maxStylesheetOrigins  = 16
	maxStylesheetBytes    = 2048
	maxStylesheetWarnings = 256
)

type stylesheetBudget struct {
	origins []string
	bytes   int
}

type stylesheetLimit string

const (
	stylesheetCountLimit stylesheetLimit = "origin count"
	stylesheetBytesLimit stylesheetLimit = "header bytes"
)

func (b *stylesheetBudget) add(origin string) stylesheetLimit {
	if slices.Contains(b.origins, origin) {
		return ""
	}
	if len(b.origins) == maxStylesheetOrigins {
		return stylesheetCountLimit
	}
	// Count the space prepended by the CSP writer as well as the source.
	cost := len(origin) + 1
	if b.bytes+cost > maxStylesheetBytes {
		return stylesheetBytesLimit
	}
	b.origins = append(b.origins, origin)
	b.bytes += cost
	return ""
}

type invalidStoredFragment struct {
	pageID int64
	field  atom.Atom
	digest [sha256.Size]byte
}

type stylesheetWarning struct {
	pageID int64
	limit  stylesheetLimit
}

type stylesheetWarnings struct {
	mu   sync.Mutex
	seen map[stylesheetWarning]struct{}
}

func (w *stylesheetWarnings) first(key stylesheetWarning) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, seen := w.seen[key]; seen {
		return false
	}
	if len(w.seen) == maxStylesheetWarnings {
		clear(w.seen)
	}
	if w.seen == nil {
		w.seen = make(map[stylesheetWarning]struct{})
	}
	w.seen[key] = struct{}{}
	return true
}

var (
	warnedInvalidFragments sync.Map
	warnedStylesheetLimits stylesheetWarnings
)

const (
	selectFragments = `SELECT
		COALESCE(s.head,''), COALESCE(s.footer,''), COALESCE(p.head,''), COALESCE(p.footer,'')
		FROM modules m LEFT JOIN site_snippets s ON s.id=1
		LEFT JOIN page_snippets p ON p.page_id=? AND p.page_id>0`
	publishedSnippetPage = `SELECT 1 FROM pages WHERE id = p.page_id AND status = 'published'`
	activeSnippets       = ` WHERE m.name=? AND m.is_active=1`

	publicFragmentsQuery  = selectFragments + ` AND EXISTS (` + publishedSnippetPage + `)` + activeSnippets
	previewFragmentsQuery = selectFragments + activeSnippets
)

// InjectPublic adds trusted snippets to a public document. Page snippets
// must belong to a page that is still published in the snippet read snapshot.
func InjectPublic(ctx context.Context, db *sql.DB, doc []byte, pageID int64, nonce string) ([]byte, []string, error) {
	return inject(ctx, doc, nonce, pageID, func() (Values, Values, error) {
		return loadFragments(ctx, db, publicFragmentsQuery, pageID)
	})
}

// InjectPreview adds trusted snippets to an authorized interactive preview,
// including unpublished settings.
func InjectPreview(ctx context.Context, q *store.Queries, doc []byte, pageID int64, nonce string) ([]byte, []string, error) {
	return inject(ctx, doc, nonce, pageID, func() (Values, Values, error) {
		return loadFragments(ctx, q.DBHandle(), previewFragmentsQuery, pageID)
	})
}

func inject(ctx context.Context, doc []byte, nonce string, pageID int64, load func() (Values, Values, error)) ([]byte, []string, error) {
	if nonce == "" {
		return doc, nil, nil
	}
	site, page, err := load()
	if err != nil || (site == (Values{}) && page == (Values{})) {
		return doc, nil, err
	}
	body, sources := storedFragments.insert(ctx, doc, site, page, nonce, pageID)
	return body, sources, nil
}

func loadFragments(ctx context.Context, db store.DBTX, query string, pageID int64) (site, page Values, err error) {
	// Read both scopes and the live switch together, including for cached pages.
	err = db.QueryRowContext(ctx, query, pageID, Name).Scan(&site.Head, &site.Footer, &page.Head, &page.Footer)
	if errors.Is(err, sql.ErrNoRows) {
		// Deactivation may have won the race with rendering the layout.
		err = nil
	}
	return site, page, err
}

// documentEndTags finds insertion points without reserializing the layout.
// Raw text, attributes and comments can contain lookalike end tags.
func documentEndTags(doc []byte) (head, body int) {
	z := html.NewTokenizer(bytes.NewReader(doc))
	head, body = -1, -1
	// The tokenizer handles HTML raw text on its own. Track open elements
	// inside SVG and MathML to recognize foreign tags and integration points.
	var stack []layoutElement
	for offset := 0; ; {
		var current layoutElement
		if len(stack) != 0 {
			current = stack[len(stack)-1]
		}
		z.AllowCDATA(current.namespace != 0)
		kind := z.Next()
		if kind == html.ErrorToken {
			return head, body
		}
		length := len(z.Raw())
		switch kind {
		case html.StartTagToken, html.SelfClosingTagToken:
			stack = trackLayoutStartTag(z, kind, stack, current)
		case html.EndTagToken:
			name, _ := z.TagName()
			if len(stack) != 0 {
				for i := len(stack) - 1; i >= 0; i-- {
					if stack[i].name == string(name) {
						stack = stack[:i]
						break
					}
				}
				break
			}
			switch string(name) {
			case "head":
				if head < 0 {
					head = offset
				}
			case "body":
				body = offset
			}
		}
		offset += length
	}
}

type layoutElement struct {
	name            string
	namespace       atom.Atom
	htmlIntegration bool
}

func trackLayoutStartTag(z *html.Tokenizer, kind html.TokenType, stack []layoutElement, parent layoutElement) []layoutElement {
	name, hasAttr := z.TagName()
	namespace := parent.namespace
	if namespace == 0 || parent.parsesHTMLChild(string(name)) {
		switch string(name) {
		case "svg":
			namespace = atom.Svg
		case "math":
			namespace = atom.Math
		default:
			namespace = 0
		}
	}
	if namespace != 0 {
		// The tokenizer enters raw text even for a self-closing tag.
		z.NextIsNotRawText()
		if kind == html.SelfClosingTagToken {
			return stack
		}
	} else if len(stack) == 0 || isLayoutVoidElement(string(name)) {
		return stack
	}
	element := layoutElement{name: string(name), namespace: namespace}
	element.htmlIntegration = isLayoutIntegrationPoint(element, z, hasAttr)
	return append(stack, element)
}

func (e layoutElement) parsesHTMLChild(name string) bool {
	if e.namespace == atom.Math {
		if e.name == "annotation-xml" {
			return e.htmlIntegration || name == "svg"
		}
		if name == "mglyph" || name == "malignmark" {
			return false
		}
	}
	return e.htmlIntegration
}

func isLayoutIntegrationPoint(e layoutElement, z *html.Tokenizer, hasAttr bool) bool {
	switch e.namespace {
	case atom.Svg:
		return e.name == "foreignobject" || e.name == "desc" || e.name == "title"
	case atom.Math:
		switch e.name {
		case "mi", "mo", "mn", "ms", "mtext":
			return true
		case "annotation-xml":
			for hasAttr {
				key, value, more := z.TagAttr()
				if string(key) == "encoding" {
					return bytes.EqualFold(value, []byte("text/html")) || bytes.EqualFold(value, []byte("application/xhtml+xml"))
				}
				hasAttr = more
			}
		}
	}
	return false
}

func isLayoutVoidElement(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

func (c *fragmentCache) insert(ctx context.Context, doc []byte, site, page Values, nonce string, pageID int64) ([]byte, []string) {
	if len(doc) == 0 {
		return nil, nil
	}
	head, body := documentEndTags(doc)
	// A body close before a head insertion cannot be used as an insertion point.
	if body < head && (site.Head != "" || page.Head != "") {
		body = -1
	}
	type fragment struct {
		raw        string
		inspection fragmentInspection
	}
	prepare := func(pos int, placement atom.Atom, raw, scope string, ownerID int64) fragment {
		if pos < 0 || raw == "" {
			return fragment{}
		}
		key := fragmentKey{placement, sha256.Sum256([]byte(raw))}
		result, err := c.lookup(key, raw)
		if err != nil {
			warning := invalidStoredFragment{ownerID, placement, key.digest}
			if _, seen := warnedInvalidFragments.LoadOrStore(warning, true); !seen {
				field := "head"
				if placement == atom.Body {
					field = "footer"
				}
				slog.WarnContext(service.WithoutEventLog(ctx), "skipping invalid stored snippet",
					"scope", scope, "field", field, "page_id", ownerID, "error", err)
			}
			return fragment{}
		}
		return fragment{raw, result}
	}
	siteHead := prepare(head, atom.Head, site.Head, "site", 0)
	pageHead := prepare(head, atom.Head, page.Head, "page", pageID)
	siteFooter := prepare(body, atom.Body, site.Footer, "site", 0)
	pageFooter := prepare(body, atom.Body, page.Footer, "page", pageID)

	// Reserve site origins before page origins, as in save-time validation.
	var budget stylesheetBudget
	for _, part := range [...]fragment{siteHead, siteFooter, pageHead, pageFooter} {
		for _, origin := range part.inspection.origins {
			if limit := budget.add(origin); limit != "" && warnedStylesheetLimits.first(stylesheetWarning{pageID, limit}) {
				slog.WarnContext(service.WithoutEventLog(ctx), "dropping snippet stylesheet origins above response limit",
					"page_id", pageID, "reason", string(limit), "max_origins", maxStylesheetOrigins, "max_bytes", maxStylesheetBytes)
			}
		}
	}

	var out bytes.Buffer
	start := 0
	appendAt := func(pos int, fragments ...fragment) {
		for _, part := range fragments {
			if part.raw == "" {
				continue
			}
			out.Write(doc[start:pos])
			start = pos
			part.inspection.write(&out, part.raw, nonce)
			out.WriteByte('\n')
		}
	}
	appendAt(head, siteHead, pageHead)
	appendAt(body, siteFooter, pageFooter)
	out.Write(doc[start:])
	return out.Bytes(), budget.origins
}

func inspectFragment(raw string, placement atom.Atom) (fragmentInspection, error) {
	if strings.ContainsRune(raw, 0) {
		return fragmentInspection{}, errFragment
	}
	if len(raw) > maxFieldBytes {
		return fragmentInspection{}, ErrTooLarge
	}
	if raw == "" {
		return fragmentInspection{}, nil
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "<![cdata[") {
		return fragmentInspection{}, errFragment
	}

	// A tokenizer accepts EOF inside raw text and comments. Check that a
	// marker after the same newline used for insertion is a separate token.
	const marker = "ocms-snippet-boundary"
	probe := marker
	for i := 0; strings.Contains(lower, probe); i++ {
		probe = marker + "-" + strconv.Itoa(i) + "-probe"
	}
	// The leading comment detects an open foreign element before a meta tag
	// could close it. The trailing comment also checks where parsing resumes.
	input := raw + "\n<!--" + probe + "--><meta " + probe + "><!--" + probe + "-end-->"
	boundary := len(raw) + 1
	z := html.NewTokenizer(strings.NewReader(input))
	var marked strings.Builder
	var nonceTags map[string]struct{}
	var result fragmentInspection
	markedUntil := 0
	var rawText atom.Atom
	for offset := 0; ; {
		kind := z.Next()
		if offset == boundary && kind == html.CommentToken {
			break
		}
		tagStart := offset
		offset += len(z.Raw())
		if kind == html.ErrorToken || offset > boundary {
			return fragmentInspection{}, errFragment
		}
		switch kind {
		case html.TextToken:
			if rawText != 0 && hasAmbiguousRawText(string(z.Raw())) {
				return fragmentInspection{}, errFragment
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			tag := z.Token()
			switch tag.DataAtom {
			case atom.Html, atom.Head, atom.Body, atom.Base:
				return fragmentInspection{}, errFragment
			case atom.Script, atom.Style:
				if kind == html.EndTagToken {
					rawText = 0
				} else {
					rawText = tag.DataAtom
				}
			}
			// The parsed tree must contain exactly one nonce target for each marker.
			if kind == html.EndTagToken {
				continue
			}
			// The tokenizer can normalize tag names. Find the marker offset
			// from the original bytes and HTML tag-name delimiters.
			if tag.DataAtom == atom.Script || slices.ContainsFunc(tag.Attr, isHTMXAttribute) {
				if nonceTags == nil {
					nonceTags = make(map[string]struct{})
				}
				id := strconv.Itoa(tagStart)
				nonceTags[id] = struct{}{}
				nameStart := tagStart + 1
				nameLen := strings.IndexAny(input[nameStart:offset], " \t\n\r\f/>")
				if nameLen < 0 {
					return fragmentInspection{}, errFragment
				}
				nameEnd := nameStart + nameLen
				marked.WriteString(input[markedUntil:nameEnd])
				marked.WriteString(" " + probe + "=" + id)
				markedUntil = nameEnd
			}
			tag, script, hx, nonceChanged := prepareFragmentTag(tag)
			if nonceChanged {
				result.tags = append(result.tags, fragmentTag{tagStart, offset, tag, script, hx})
			}
		}
	}
	if markedUntil != 0 {
		marked.WriteString(input[markedUntil:])
		input = marked.String()
	}

	// ParseFragment returns the context's direct children. Token boundaries
	// alone cannot detect elements which keep the parser inside the fragment.
	root := &html.Node{Type: html.ElementNode, DataAtom: placement, Data: placement.String()}
	nodes, err := html.ParseFragment(strings.NewReader(input), root)
	if err != nil || len(nodes) < 3 {
		return fragmentInspection{}, errFragment
	}
	before, element, after := nodes[len(nodes)-3], nodes[len(nodes)-2], nodes[len(nodes)-1]
	if !isFragmentMarker(before, probe) || !isFragmentMarker(after, probe+"-end") ||
		element.Type != html.ElementNode || element.Namespace != "" || element.DataAtom != atom.Meta ||
		len(element.Attr) != 1 || element.Attr[0].Key != probe {
		return fragmentInspection{}, errFragment
	}
	// Within foreign content the tree builder can tokenize descendants
	// differently, for example an HTML script within an SVG title.
	for _, node := range nodes[:len(nodes)-3] {
		root.AppendChild(node)
	}
	for node := range root.Descendants() {
		if node.Type == html.TextNode && (node.Parent.DataAtom == atom.Script || node.Parent.DataAtom == atom.Style) &&
			hasAmbiguousRawText(node.Data) {
			return fragmentInspection{}, errFragment
		}
		if node.Type != html.ElementNode {
			continue
		}
		switch node.DataAtom {
		case atom.Html, atom.Head, atom.Body, atom.Base:
			return fragmentInspection{}, errFragment
		case atom.Script:
			if node.Namespace != "" {
				return fragmentInspection{}, errFragment
			}
		case atom.Link:
			if node.Namespace == "" && !insideInertMarkup(node) {
				if origin := stylesheetOrigin(node.Attr); origin != "" {
					result.origins = append(result.origins, origin)
				}
			}
		}
		if node.DataAtom == atom.Script || slices.ContainsFunc(node.Attr, isHTMXAttribute) {
			index := slices.IndexFunc(node.Attr, func(attr html.Attribute) bool { return attr.Key == probe })
			if index < 0 {
				return fragmentInspection{}, errFragment
			}
			id := node.Attr[index].Val
			if _, ok := nonceTags[id]; !ok {
				return fragmentInspection{}, errFragment
			}
			delete(nonceTags, id)
		}
	}
	if len(nonceTags) != 0 {
		return fragmentInspection{}, errFragment
	}
	return result, nil
}

func insideInertMarkup(node *html.Node) bool {
	for ancestor := node.Parent; ancestor != nil; ancestor = ancestor.Parent {
		if ancestor.Namespace == "" && (ancestor.DataAtom == atom.Template || ancestor.DataAtom == atom.Noscript) {
			return true
		}
	}
	return false
}

func isHTMXAttribute(attr html.Attribute) bool {
	return strings.HasPrefix(attr.Key, "hx-") || strings.HasPrefix(attr.Key, "data-hx-")
}

func isFragmentMarker(node *html.Node, marker string) bool {
	return node.Type == html.CommentNode && node.Data == marker
}

func hasAmbiguousRawText(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "<!--") || strings.Contains(lower, "<script")
}

func prepareFragmentTag(tag html.Token) (clean html.Token, script, hx, changed bool) {
	// A pasted nonce alone must not expose the fresh nonce in a readable attribute.
	before := len(tag.Attr)
	script = tag.DataAtom == atom.Script
	tag.Attr = slices.DeleteFunc(tag.Attr, func(a html.Attribute) bool {
		return (script && a.Key == "nonce") || a.Key == "hx-nonce" || a.Key == "data-hx-nonce"
	})
	hx = slices.ContainsFunc(tag.Attr, isHTMXAttribute)
	return tag, script, hx, script || hx || len(tag.Attr) != before
}

func (f fragmentInspection) write(out *bytes.Buffer, raw, nonce string) {
	start := 0
	for _, entry := range f.tags {
		tag := entry.tag
		tag.Attr = slices.Clone(tag.Attr)
		if entry.script {
			tag.Attr = append(tag.Attr, html.Attribute{Key: "nonce", Val: nonce})
		}
		if entry.hx {
			tag.Attr = append(tag.Attr, html.Attribute{Key: "hx-nonce", Val: nonce})
		}
		out.WriteString(raw[start:entry.start])
		out.WriteString(tag.String())
		start = entry.end
	}
	out.WriteString(raw[start:])
}

func stylesheetOrigin(attrs []html.Attribute) string {
	var rel, href string
	var hasRel, hasHref bool
	for _, a := range attrs {
		switch a.Key {
		case "rel":
			if hasRel {
				return ""
			}
			rel, hasRel = a.Val, true
		case "href":
			if hasHref {
				return ""
			}
			href, hasHref = a.Val, true
		}
	}
	if !slices.Contains(strings.Fields(strings.ToLower(rel)), "stylesheet") {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || strings.Contains(u.Host, "*") {
		return ""
	}
	origin := "https://" + strings.ToLower(u.Host)
	if !middleware.IsCSPHostSource(origin) {
		return ""
	}
	if strings.TrimLeft(u.Port(), "0") == "443" {
		origin = "https://" + strings.ToLower(u.Hostname())
	}
	return origin
}

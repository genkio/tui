package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/PuerkitoBio/goquery"
	"github.com/genkio/tui/core"
)

const (
	searchQueryRunes = 300
	searchTermRunes  = 60
	searchTerms      = 8
	// What one search holds in memory, newest first. A word this common is not
	// narrowed by reading further back.
	searchMax      = 5000
	searchPassages = 40
)

type searchScope struct{ Title, Body, Summary bool }

func parseSearchScope(in []string) searchScope {
	s := searchScope{
		Title: slices.Contains(in, "title"), Body: slices.Contains(in, "body"), Summary: slices.Contains(in, "summary"),
	}
	if s == (searchScope{}) {
		return searchScope{Title: true, Body: true}
	}
	return s
}

func (s searchScope) values() url.Values {
	v := url.Values{}
	for _, f := range []struct {
		on   bool
		name string
	}{{s.Title, "title"}, {s.Body, "body"}, {s.Summary, "summary"}} {
		if f.on {
			v.Add("in", f.name)
		}
	}
	return v
}

func (s searchScope) items() bool { return s.Title || s.Body }

func searchQuery(q string) string {
	r := []rune(strings.TrimSpace(q))
	return strings.TrimSpace(string(r[:min(len(r), searchQueryRunes)]))
}

// parseTerms splits a query into what an item must all carry. Quotes hold a
// phrase together.
func parseTerms(q string) []string {
	q = strings.NewReplacer("“", `"`, "”", `"`).Replace(q)
	var out []string
	for i, part := range strings.Split(q, `"`) {
		words := strings.Fields(part)
		if i%2 == 1 {
			words = []string{strings.Join(words, " ")}
		}
		for _, w := range words {
			w = strings.ToLower(clipTerm(w))
			if w != "" && !slices.Contains(out, w) && len(out) < searchTerms {
				out = append(out, w)
			}
		}
	}
	return out
}

func clipTerm(s string) string {
	r := []rune(strings.TrimSpace(s))
	return strings.TrimSpace(string(r[:min(len(r), searchTermRunes)]))
}

// searcher looks through everything stored, read or not. It has connections of
// its own: the server's one connection would hold up every mark and save for as
// long as a scan takes.
//
// A plain scan, not FTS5. More than half the titles are Chinese or Japanese,
// which its default tokenizer cannot split into words, and its trigram one finds
// nothing for a two-character word and outweighs the database it indexes.
type searcher struct {
	db      *feedDB
	digests *digestStore
	find    func(app, id string) (core.Item, bool)
}

func openSearcher(path string, digests *digestStore, find func(app, id string) (core.Item, bool)) (*searcher, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=query_only(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	return &searcher{db: &feedDB{db: db, path: path}, digests: digests, find: find}, nil
}

func (s *searcher) close() error { return s.db.close() }

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// items is what carries every term, newest first. What the keywords blocked is
// left out: it was asked not to be seen.
func (s *searcher) items(ctx context.Context, terms []string, scope searchScope, limit int) ([]core.Item, error) {
	if len(terms) == 0 || !scope.items() {
		return nil, nil
	}
	var where strings.Builder
	var args []any
	for _, t := range terms {
		like := "%" + likeEscaper.Replace(t) + "%"
		var any []string
		if scope.Title {
			// A post with no title is all body, and that is what its card shows.
			any = append(any, `i.title LIKE ? ESCAPE '\'`, `(i.title = '' AND i.body LIKE ? ESCAPE '\')`)
			args = append(args, like, like)
		}
		if scope.Body {
			any = append(any, `i.body LIKE ? ESCAPE '\'`,
				// stored as a blob, which json_extract would read as JSONB
				`(length(i.quote_json) > 4 AND json_extract(CAST(i.quote_json AS TEXT), '$.text') LIKE ? ESCAPE '\')`)
			args = append(args, like, like)
		}
		where.WriteString(" AND (" + strings.Join(any, " OR ") + ")")
	}
	rows, err := s.db.db.QueryContext(ctx, `SELECT `+itemColumns+` FROM items i
LEFT JOIN feed_items f ON f.app = i.app AND f.id = i.id
WHERE NOT EXISTS (SELECT 1 FROM blocked_items b WHERE b.app = i.app AND b.id = i.id)`+where.String()+`
ORDER BY COALESCE(NULLIF(i.published_at, ''), f.first_seen, '') DESC, i.app, i.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now()
	var out []core.Item
	for rows.Next() {
		var w core.Wire
		if err := scanWire(rows, &w); err != nil {
			return nil, err
		}
		it := w.Item(now)
		if !it.At.IsZero() {
			it.Age = humanAgo(it.At)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// passage is one bullet or paragraph of a stored summary, which is as much of
// it as answers a search. App and ID are the item it cites or was written about.
type passage struct {
	App, ID string
	From    string
	Href    string
	HTML    template.HTML
	text    string
	at      string
}

// passages searches the prose of the summaries and the discussion gists, newest
// first. Every term has to be in the one passage: a digest covers a couple of
// hundred items, and two words from different ends of it are not a match.
func (s *searcher) passages(terms []string, limit int) ([]passage, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	var out []passage
	for _, d := range s.digests.prose() {
		for _, p := range matchProse(d.HTML, terms) {
			p.at = d.Generated
			p.From = "summary, " + agoOf(d.Generated)
			if d.Marked != "" {
				p.Href = digestHref(url.Values{}, d.ID)
			}
			out = append(out, p)
		}
	}
	gists, err := s.db.loadGists()
	if err != nil {
		return nil, err
	}
	for _, g := range gists {
		for _, p := range matchProse(g.HTML, terms) {
			p.App, p.ID, p.at = g.App, g.ID, g.Generated
			p.From, p.Href = "discussion, "+agoOf(g.Generated), itemHref(g.App, g.ID)
			if it, ok := s.find(g.App, g.ID); ok {
				p.From = "discussion of " + clipRunes(oneLine(headTitle(it)), 80)
			}
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at > out[j].at })
	return out[:min(len(out), limit)], nil
}

func agoOf(stamp string) string {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return "some time ago"
	}
	return humanAgo(at)
}

// matchProse picks the blocks of stored HTML whose text carries every term. The
// text, never the markup: "link" and "reddit" are in every digest's hrefs.
func matchProse(src string, terms []string) []passage {
	low := strings.ToLower(src)
	for _, t := range terms {
		// Cheaper than parsing hundreds of digests, for a term that escaping cannot
		// have changed. A word half in bold is the one match it gives up.
		if !strings.ContainsAny(t, "&<>\"' ") && !strings.Contains(low, t) {
			return nil
		}
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(src))
	if err != nil {
		return nil
	}
	var out []passage
	doc.Find("li, p").Each(func(_ int, b *goquery.Selection) {
		if b.Is("p") && b.ParentsFiltered("li").Length() > 0 || b.Find("li").Length() > 0 {
			return
		}
		text := oneLine(b.Text())
		low := strings.ToLower(text)
		for _, t := range terms {
			if !strings.Contains(low, t) {
				return
			}
		}
		inner, err := b.Html()
		if err != nil {
			return
		}
		p := passage{HTML: template.HTML(inner), text: text}
		if href, ok := b.Find(`a[href^="/item?"]`).First().Attr("href"); ok {
			if u, err := url.Parse(href); err == nil {
				p.App, p.ID = u.Query().Get("app"), u.Query().Get("id")
			}
		}
		out = append(out, p)
	})
	return out
}

// prose is every digest without the items behind it, which run to hundreds
// apiece.
func (s *digestStore) prose() []storedDigest {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]storedDigest, 0, len(s.all))
	for _, d := range s.all {
		out = append(out, storedDigest{ID: d.ID, HTML: d.HTML, Generated: d.Generated, Marked: d.Marked})
	}
	return out
}

// excerpt is n runes of a body from around the first of the terms, so what an
// item matched on is in what the model is given of it.
func excerpt(body string, terms []string, n int) string {
	r := []rune(body)
	if len(r) <= n {
		return body
	}
	low := make([]rune, len(r))
	for i, c := range r {
		low[i] = unicode.ToLower(c)
	}
	first := -1
	for _, t := range terms {
		if i := runeIndex(low, []rune(t)); i >= 0 && (first < 0 || i < first) {
			first = i
		}
	}
	if first < n*3/4 {
		return clipRunes(body, n)
	}
	return "[…] " + clipRunes(string(r[first-n/4:]), n)
}

func runeIndex(s, sub []rune) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if slices.Equal(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// searchPage is what a results page says over its cards.
type searchPage struct {
	Query    string
	Scope    searchScope
	Found    int
	Capped   bool
	From, To int
	Newer    string
	Older    string
	Passages []passage
	Asked    bool
	Answer   *answer // nil when asked for and no longer held
}

// handleSearch renders /?q=: a keyword search, or with ?ask= the answer a
// question came to, over the items it was written from. Neither marks anything
// read: this is looking something up, not getting through the feed.
func handleSearch(w http.ResponseWriter, r *http.Request, loader *pageLoader, find *searcher, asks *asker, cache *feedCache, saved *savedStore, block *blocker, rendered *renderedItems) {
	tmpl, err := loader.load()
	if err != nil {
		http.Error(w, "page template: "+err.Error(), http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	page := &searchPage{Query: searchQuery(q.Get("q")), Scope: parseSearchScope(q["in"])}
	var all []core.Item
	if id := q.Get("ask"); id != "" {
		page.Asked = true
		if a, ok := asks.get(id); ok {
			page.Answer, page.Query, page.Scope = &a, a.Query, a.Scope
			a.HTML = template.HTML(digestRows(string(a.HTML), find.find, saved.has))
			all = a.Items
		}
	} else {
		terms := parseTerms(page.Query)
		all, err = find.items(r.Context(), terms, page.Scope, searchMax+1)
		if err == nil && page.Scope.Summary {
			page.Passages, err = find.passages(terms, searchPassages)
		}
		if err != nil {
			if r.Context().Err() == nil {
				http.Error(w, "search: "+err.Error(), http.StatusInternalServerError)
			}
			return
		}
		if len(all) > searchMax {
			all, page.Capped = all[:searchMax], true
		}
	}

	sel := parseSel(q)
	tally := tallyItems(all)
	items := selectItems(all, sel)
	page.Found = len(items)
	if q.Get("json") == "1" {
		rendered.put(items)
		w.Header().Set("Content-Type", "application/json")
		writeJSONItems(w, items, nil, feedAPIResponse{})
		return
	}
	from, _ := strconv.Atoi(q.Get("from"))
	from = max(0, min(from, len(items)))
	to := min(from+listWindow, len(items))
	if from > 0 {
		page.Newer = searchHref(q, max(0, from-listWindow))
	}
	if to < len(items) {
		page.Older = searchHref(q, to)
	}
	page.From, page.To = from+1, to
	items = items[from:to]
	rendered.put(items)
	writePage(w, tmpl, pageInput{
		items: items, total: page.Found, now: time.Now(), saved: saved, block: block,
		sel: sel, tally: &tally, query: q, search: page,
		skipped: cache.skippedCount(), feedUnread: cache.unreadCount(),
	})
}

func searchHref(q url.Values, from int) string {
	out := url.Values{}
	for k, v := range q {
		out[k] = v
	}
	out.Del("from")
	if from > 0 {
		out.Set("from", strconv.Itoa(from))
	}
	return "/?" + out.Encode()
}

// citedHTML renders a model's prose with no way out of this server in it: no
// images, and no links but to items keep allows, which come back in the order
// they are cited. What it read is strangers' posts, and one can ask for an image
// whose address carries the rest of them as well as a person can.
func citedHTML(md string, keep func(key string) bool) (string, []string) {
	src := linkify(unswapCitations(md))
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(src))
	if err != nil {
		return html.EscapeString(md), nil
	}
	doc.Find("img").Remove()
	var cited []string
	doc.Find("a").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		if u, err := url.Parse(href); err == nil && u.Scheme == "" && u.Host == "" && u.Path == "/item" {
			key := core.Key(u.Query().Get("app"), u.Query().Get("id"))
			if keep(key) {
				if !slices.Contains(cited, key) {
					cited = append(cited, key)
				}
				return
			}
		}
		a.ReplaceWithHtml(html.EscapeString(a.Text()))
	})
	out, err := doc.Find("body").Html()
	if err != nil {
		return html.EscapeString(md), nil
	}
	return out, cited
}

// proseHTML is citedHTML for a briefing, which may cite any item.
func proseHTML(md string) string {
	out, _ := citedHTML(md, func(string) bool { return true })
	return out
}

func writeAskJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

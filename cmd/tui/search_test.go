package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genkio/tui/core"
)

type searchRig struct {
	cache   *feedCache
	saved   *savedStore
	block   *blocker
	digests *digestStore
	find    *searcher
	asks    *asker
	loader  *pageLoader
	shown   *renderedItems
}

func newSearchRig(t *testing.T, items []core.Item) *searchRig {
	t.Helper()
	db, err := openFeedDB(filepath.Join(t.TempDir(), "feed.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.close() })
	r := &searchRig{shown: newRenderedItems()}
	if r.cache, err = loadFeedCacheDB(db); err != nil {
		t.Fatal(err)
	}
	r.cache.upsert(items, time.Now())
	if err := r.cache.save(); err != nil {
		t.Fatal(err)
	}
	if r.saved, err = loadSavedDB(db); err != nil {
		t.Fatal(err)
	}
	if r.block, err = loadBlockerDB(db); err != nil {
		t.Fatal(err)
	}
	if r.digests, err = newDigestStore(db); err != nil {
		t.Fatal(err)
	}
	r.find, err = openSearcher(db.path, r.digests, func(app, id string) (core.Item, bool) {
		return findItem(app, id, time.Now(), r.cache, r.saved, r.shown)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.find.close() })
	r.asks = newAsker(r.find)
	if r.loader, err = newPageLoader(""); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *searchRig) page(t *testing.T, href string) string {
	t.Helper()
	w := httptest.NewRecorder()
	handleSearch(w, httptest.NewRequest(http.MethodGet, href, nil), r.loader, r.find, r.asks, r.cache, r.saved, r.block, r.shown)
	if w.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", href, w.Code, w.Body)
	}
	return w.Body.String()
}

func archive() []core.Item {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 9, 0, 0, 0, time.UTC) }
	return []core.Item{
		{App: "reddit", ID: "1", Source: "r/ios", Title: "Control an iPhone from an agent", Body: "a daemon", At: day(1)},
		{App: "inoreader", ID: "2", Source: "News", Title: "Phones", Body: "the iPhone sells 100% more", At: day(3)},
		{App: "x", ID: "3", Source: "@a", Title: "去东京吃饭", Body: "去东京吃饭", At: day(2)},
		{App: "x", ID: "4", Source: "@b", Body: "untitled iphone post", At: day(4)},
		{App: "x", ID: "5", Source: "@c", Title: "look", Body: "look", At: day(5), Quote: &core.Quote{Source: "@d", Text: "an <iPhone> quoted"}},
		{App: "reddit", ID: "6", Source: "r/a_b", Title: "snake_case", At: day(6)},
		{App: "reddit", ID: "7", Source: "r/a_b", Title: "snakeXcase", At: day(7)},
	}
}

func TestSearchItems(t *testing.T) {
	r := newSearchRig(t, archive())
	title, body := searchScope{Title: true}, searchScope{Body: true}
	for _, tc := range []struct {
		q     string
		scope searchScope
		want  string
	}{
		{"iPhone", searchScope{Title: true, Body: true}, "5,4,2,1"},
		{"iphone", title, "4,1"},
		{"iphone", body, "5,4,2"},
		{"agent iphone", title, "1"},
		{`"agent iphone"`, title, ""},
		{`“an agent”`, title, "1"},
		{"东京", title, "3"},
		{"snake_case", title, "6"},
		{"100%", body, "2"},
		{"%", body, "2"},
		{"iphone", searchScope{Summary: true}, ""},
		{"  ", title, ""},
	} {
		got, err := r.find.items(context.Background(), parseTerms(tc.q), tc.scope, 100)
		if err != nil {
			t.Fatal(err)
		}
		if ids := itemIDList(got); ids != tc.want {
			t.Errorf("%q in %+v = %s, want %s", tc.q, tc.scope, ids, tc.want)
		}
	}
}

func TestSearchLeavesOutWhatIsBlocked(t *testing.T) {
	r := newSearchRig(t, archive())
	if err := r.block.setKeywords([]string{"agent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.block.purge(r.cache, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := r.find.items(context.Background(), []string{"iphone"}, searchScope{Title: true}, 100)
	if err != nil || itemIDList(got) != "4" {
		t.Errorf("found %s, %v, want the blocked one left out", itemIDList(got), err)
	}
}

func TestSearchSummaries(t *testing.T) {
	r := newSearchRig(t, archive())
	job := summaryJob{HTML: linkify("Mostly phones.\n\n- [Phone control](/item?app=reddit&id=1): a daemon for iPhones\n- [Dinner](/item?app=x&id=3): Tokyo & food"), Generated: "2026-12-05T00:00:00Z"}
	if err := r.digests.add(job, archive()); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		"daemon": "1", "tokyo food": "3", `"tokyo & food"`: "3", "daemon tokyo": "", "href": "", "reddit": "", "mostly": "",
	} {
		got, err := r.find.passages(parseTerms(q), 10)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, p := range got {
			ids = append(ids, p.ID)
		}
		if strings.Join(ids, ",") != want {
			t.Errorf("%q = %v, want %q", q, ids, want)
		}
		if q == "mostly" && len(got) != 1 {
			t.Errorf("the opening paragraph was not found: %+v", got)
		}
	}
	page := r.page(t, "/?q=daemon&in=summary")
	if !strings.Contains(page, "1 in summaries") || strings.Contains(page, "Nothing stored carries") {
		t.Error("the page does not show what the summaries hold")
	}
}

// Looking something up is not reading the feed, and nothing on its page may
// clear any of it.
func TestSearchPage(t *testing.T) {
	r := newSearchRig(t, archive())
	page := r.page(t, "/?q=iphone&deck=1")
	for _, want := range []string{`data-searchview="true"`, `data-swipe="false"`, `<span class="fq">iphone</span> · 4 items`, `value="iphone"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	for _, no := range []string{`id="markAll"`, "No reader app is logged in", `class="pager"`} {
		if strings.Contains(page, no) {
			t.Errorf("the page has %s", no)
		}
	}
	if narrowed := r.page(t, "/?q=iphone&app=x"); !strings.Contains(narrowed, "· 2 items") {
		t.Error("a source chip does not narrow the results")
	}
	if none := r.page(t, "/?q=nothinglikeit"); !strings.Contains(none, "Nothing stored carries") {
		t.Error("an empty search does not say so")
	}
	if hurt := r.page(t, "/?q="+url.QueryEscape(`"><script>x`)); strings.Contains(hurt, `"><script>x`) {
		t.Error("the query is not escaped")
	}
}

func TestSearchPages(t *testing.T) {
	var many []core.Item
	for i := range listWindow + 5 {
		many = append(many, core.Item{App: "x", ID: string(rune('a'+i/26)) + string(rune('a'+i%26)), Title: "same"})
	}
	r := newSearchRig(t, many)
	first := r.page(t, "/?q=same")
	if !strings.Contains(first, "105 items, newest first, 1 to 100") || !strings.Contains(first, "from=100") {
		t.Error("the first page does not lead to the second")
	}
	second := r.page(t, "/?q=same&from=100")
	if strings.Count(second, "<article") != 5 || !strings.Contains(second, `class="newer"`) {
		t.Errorf("the second page has %d cards", strings.Count(second, "<article"))
	}
}

func (r *searchRig) answered(t *testing.T, q string, replies ...string) (answer, []string) {
	t.Helper()
	var prompts []string
	r.asks.ask = func(_ context.Context, prompt string) (string, error) {
		prompts = append(prompts, prompt)
		if len(prompts) > len(replies) {
			return "", errors.New("asked once too often")
		}
		return replies[len(prompts)-1], nil
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go r.asks.serve(ctx)
	w := httptest.NewRecorder()
	handleAsk(w, postForm("/ask", url.Values{"q": {q}, "in": {"title", "body", "summary"}}), r.asks)
	if w.Code != http.StatusAccepted {
		t.Fatalf("ask = %d %s", w.Code, w.Body)
	}
	id := r.asks.order[len(r.asks.order)-1]
	for range 500 {
		if a, _ := r.asks.get(id); a.State != "running" {
			return a, prompts
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no answer")
	return answer{}, nil
}

func TestAsk(t *testing.T) {
	r := newSearchRig(t, archive())
	a, prompts := r.answered(t, "how do I control my iphone?",
		"Sure:\n```json\n[[\"iPhone\", \"agent\"], [\"iphone\"], [\"东京\"]]\n```",
		"Use [the daemon]( /item?app=reddit&id=1 ), not [this](/item?app=reddit&id=999) or [that](https://evil.example/) ![x](https://evil.example/p.png).")
	if a.State != "done" || a.Cited != 1 {
		t.Fatalf("answer = %+v", a)
	}
	html := string(a.HTML)
	if !strings.Contains(html, `href="/item?app=reddit&amp;id=1"`) {
		t.Errorf("the citation did not survive: %s", html)
	}
	for _, no := range []string{"999\"", "evil.example/\"", "<img"} {
		if strings.Contains(html, no) {
			t.Errorf("the answer kept %s: %s", no, html)
		}
	}
	if len(a.Items) != 5 || a.Items[0].ID != "1" {
		t.Errorf("read %s, want the cited one first of five", itemIDList(a.Items))
	}
	if !strings.Contains(prompts[1], "published: 2026-12-01") || strings.Count(prompts[1], "去东京吃饭") != 1 {
		t.Errorf("the prompt is missing a date or repeats a post:\n%s", prompts[1])
	}
	page := r.page(t, "/?q=x&ask="+a.ID)
	if !strings.Contains(page, "how do I control my iphone?") || !strings.Contains(page, `data-state="done"`) {
		t.Error("the page does not show the answer")
	}
	if gone := r.page(t, "/?q=how&ask=nope"); !strings.Contains(gone, "no longer has this answer") {
		t.Error("an answer lost to a restart does not say so")
	}
}

func TestAskWithoutAPlanLooksForTheWords(t *testing.T) {
	r := newSearchRig(t, archive())
	a, _ := r.answered(t, "what is an iphone?", "I cannot help with that", "A phone.")
	if a.State != "done" || !slices.Contains(a.Searches, "iphone") || len(a.Items) == 0 {
		t.Errorf("answer = %+v", a)
	}
}

func TestAskThatFindsNothingStopsThere(t *testing.T) {
	r := newSearchRig(t, archive())
	a, prompts := r.answered(t, "zebras?", `[["zebra"]]`)
	if a.State != "done" || len(prompts) != 1 || a.HTML != "" {
		t.Errorf("answer = %+v after %d prompts", a, len(prompts))
	}
	if page := r.page(t, "/?q=x&ask="+a.ID); !strings.Contains(page, "Nothing stored matches that") {
		t.Error("the page does not say nothing matched")
	}
}

func TestAskReadsWhatASummarySaid(t *testing.T) {
	r := newSearchRig(t, archive())
	if err := r.digests.add(summaryJob{HTML: linkify("- [Dinner](/item?app=x&id=3): ramen worth the queue"), Generated: "2026-12-05T00:00:00Z"}, nil); err != nil {
		t.Fatal(err)
	}
	a, prompts := r.answered(t, "ramen?", `[["ramen"]]`, "Dinner.")
	if len(a.Items) != 1 || a.Items[0].ID != "3" || !strings.Contains(prompts[1], "a summary said: Dinner: ramen") {
		t.Errorf("read %s", itemIDList(a.Items))
	}
}

func TestParseSearches(t *testing.T) {
	if got := parseSearches(`{"no": 1}`); got != nil {
		t.Errorf("not a list = %v", got)
	}
	got := parseSearches(`[["a", "iPhone", "iphone"], [], ["b1","b2","b3","b4"], ["` + strings.Repeat("长", 90) + `"]]`)
	if len(got) != 3 || !slices.Equal(got[0], []string{"iphone"}) || len(got[1]) != askTerms || len([]rune(got[2][0])) != searchTermRunes {
		t.Errorf("searches = %v", got)
	}
}

func TestExcerptKeepsTheMatch(t *testing.T) {
	body := strings.Repeat("字", 900) + "Needle" + strings.Repeat("字", 900)
	if got := excerpt(body, []string{"needle"}, 200); !strings.Contains(got, "Needle") || len([]rune(got)) > 220 {
		t.Errorf("excerpt = %d runes, holding the match: %v", len([]rune(got)), strings.Contains(got, "Needle"))
	}
	if got := excerpt("short", []string{"x"}, 200); got != "short" {
		t.Errorf("excerpt = %q", got)
	}
}

func TestModelProseCarriesNothingToAnotherServer(t *testing.T) {
	got := proseHTML("- [ok](/item?app=x&id=1) ![p](https://evil.example/?d=secret) [out](https://evil.example/a) https://evil.example/b [cut](//evil.example/item?app=x&id=1)")
	if strings.Contains(got, "<img") || strings.Count(got, "href=") != 1 || !strings.Contains(got, `href="/item?app=x&amp;id=1"`) {
		t.Errorf("prose = %s", got)
	}
}

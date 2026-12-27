package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/genkio/tui/core"
)

// renderPage / renderCard execute the embedded page template the way handleAll
// does, so the tests cover the real markup. xTab is which x timeline the page is
// picked to: "foryou" renders it as the For You source's page.
func renderPage(t *testing.T, items []core.Item, apps, failed []string, xTab, warn string) string {
	t.Helper()
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	in := pageInput{items: items, total: len(items), apps: apps, failed: failed, now: time.Now(), warn: warn, updated: time.Now()}
	if xTab == "foryou" {
		in.sel = feedSel{Kind: "app", Key: xForYouApp}
	}
	if err := tmpl.Execute(&b, buildPageData(in)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// renderInput renders one hand-built pageInput, for the cases a fixed helper
// can't reach (a windowed backlog, a sweep in flight).
func renderInput(t *testing.T, in pageInput) string {
	t.Helper()
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, buildPageData(in)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// renderSavedPage renders the saved list the way the ?saved=1 route does.
func renderSavedPage(t *testing.T, store *savedStore) string {
	t.Helper()
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var b strings.Builder
	items := store.list(now)
	in := pageInput{
		items: items, total: len(items), now: now, saved: store, savedView: true,
		query: url.Values{"saved": {"1"}}, // the route's own param, which the chips keep
	}
	if err := tmpl.Execute(&b, buildPageData(in)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// renderSwipePage renders the feed the way ?deck=1 serves it, for the given
// authed apps.
func renderSwipePage(t *testing.T, items []core.Item, apps ...string) string {
	t.Helper()
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if len(apps) == 0 {
		apps = []string{"x", "reddit"}
	}
	in := pageInput{items: items, total: len(items), apps: apps, now: time.Now(), swipe: true}
	if err := tmpl.Execute(&b, buildPageData(in)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func renderCard(t *testing.T, it core.Item) string {
	t.Helper()
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, "card", buildCard(it, false, listClips)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestRenderCardEscapes(t *testing.T) {
	// Title differs from body here, so the card shows a title + body.
	it := core.Item{
		App:    "reddit",
		ID:     "a<b\"c",
		Title:  "<script>alert(1)</script> & \"quotes\"",
		Body:   "safe <body> & text",
		Source: "r/golang",
		Author: "bob",
		URL:    "https://example.com/?a=1&b=2",
		Age:    "2h",
	}
	out := renderCard(t, it)
	if strings.Contains(out, "<script>") {
		t.Fatal("script tag not escaped")
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Fatal("expected escaped script")
	}
	if !strings.Contains(out, "&amp;") {
		t.Fatal("expected & escaped")
	}
	// A title block and the open link in the footer are present.
	if !strings.Contains(out, "class=\"ctitle\"") {
		t.Fatalf("expected title block: %s", out)
	}
	if !strings.Contains(out, "class=\"open\"") {
		t.Fatalf("expected footer open link: %s", out)
	}
}

func TestRenderCardDedupTitle(t *testing.T) {
	// x posts carry the full text as both title and body: no duplicate title,
	// and the original post is opened only via the footer link.
	it := core.Item{
		App:    "x",
		ID:     "tweet1",
		Title:  "Hello world this is a tweet",
		Body:   "Hello world this is a tweet",
		Source: "@alice",
		URL:    "https://x.com/alice/status/tweet1",
		Age:    "5m",
	}
	out := renderCard(t, it)
	if strings.Count(out, "class=\"ctitle\"") != 0 {
		t.Fatalf("expected no duplicate title, got: %s", out)
	}
	if !strings.Contains(out, "href=\"https://x.com/alice/status/tweet1\"") {
		t.Fatal("expected the original post URL on the open link")
	}
	// Nothing else on the card links out: only the footer link.
	if strings.Count(out, "target=\"_blank\"") != 1 {
		t.Fatalf("expected exactly one external link (footer), got: %s", out)
	}
}

func TestRenderCardExpandOnlyWhenLong(t *testing.T) {
	short := core.Item{App: "reddit", ID: "1", Title: "T", Body: "short", Source: "r/g", URL: "https://e.com", Age: "1m"}
	if strings.Contains(renderCard(t, short), "expand") {
		t.Fatal("expand should not appear for short content")
	}
	long := core.Item{App: "reddit", ID: "2", Title: "T", Body: strings.Repeat("word ", 200), Source: "r/g", URL: "https://e.com", Age: "1m"}
	out := renderCard(t, long)
	// Expanding is the word count in the text; the footer only carries the
	// collapse button, hidden until something is expanded.
	if !strings.Contains(out, `class="expand hid" type="button">less`) {
		t.Fatal("expand should appear for long content")
	}
	if !strings.Contains(out, "class=\"full hid\"") {
		t.Fatal("expected a hidden full-content panel")
	}
}

// The ellipsis says there is more; the badge after it says how much more.
func TestRenderCardRemainingWordCount(t *testing.T) {
	// 200 words of 5 runes each: the 220-rune clip keeps exactly 44 of them.
	long := core.Item{App: "reddit", ID: "1", Title: "T", Body: strings.Repeat("word ", 200), Source: "r/g", URL: "https://e.com", Age: "1m"}
	out := renderCard(t, long)
	if !strings.Contains(out, `…<button class="rest" type="button" title="show the rest">+156 words</button>`) {
		t.Fatalf("expected the clipped preview to report the words left: %s", out)
	}
	if n := strings.Count(out, `class="rest"`); n != 1 {
		t.Errorf("only the clipped preview carries the badge, got %d: %s", n, out)
	}
	short := core.Item{App: "reddit", ID: "2", Title: "T", Body: "short", Source: "r/g", URL: "https://e.com", Age: "1m"}
	if out := renderCard(t, short); strings.Contains(out, `class="rest"`) {
		t.Errorf("nothing is clipped, so no word count: %s", out)
	}
}

func TestCountWords(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"one", 1},
		{"  two  words  ", 2},
		{"hi, there", 2},
		{"don't stop", 2},
		{"你好，世界", 4},       // no spaces: each rune a word, the comma none
		{"go 语言 rocks", 4}, // mixed script
	}
	for _, c := range cases {
		if got := countWords(c.in); got != c.want {
			t.Errorf("countWords(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

// Swipe mode deals one card at a time, so a body that the feed would have
// clipped often fits whole — but the cap still exists.
func TestSwipeClipsLater(t *testing.T) {
	body := strings.Repeat("word ", 60) // 300 runes: past the feed's clip, inside the deck's
	if !strings.Contains(renderCard(t, core.Item{App: "reddit", ID: "1", Title: "T", Body: body}), `class="rest"`) {
		t.Fatal("the feed should still clip a 300-rune body")
	}
	deck := buildCard(core.Item{App: "reddit", ID: "1", Title: "T", Body: body}, false, swipeClips)
	if strings.Contains(string(deck.PreviewBody), `class="rest"`) {
		t.Errorf("a swiped card has room for this whole body: %s", deck.PreviewBody)
	}
	if deck.Expand {
		t.Error("nothing is clipped, so the card needs no expand control")
	}
	long := buildCard(core.Item{App: "reddit", ID: "2", Title: "T", Body: strings.Repeat("word ", 200)}, false, swipeClips)
	if !strings.Contains(string(long.PreviewBody), `class="rest"`) {
		t.Errorf("1000 runes is past even the deck's cap: %s", long.PreviewBody)
	}
}

// The deck wraps the cards and keeps the footer actions; the feed does neither.
func TestRenderPageSwipeDeck(t *testing.T) {
	items := []core.Item{{App: "x", ID: "1", Title: "a"}, {App: "reddit", ID: "2", Title: "b"}}
	deck := renderSwipePage(t, items)
	if !strings.Contains(deck, `<div class="deckwrap"><div class="deck" id="deck">`) {
		t.Fatalf("expected the cards wrapped in a centered deck: %s", deck)
	}
	if !strings.Contains(deck, `data-swipe="true"`) {
		t.Error("the page should tell its script it is in swipe mode")
	}
	if strings.Count(deck, `class="share"`) != 2 {
		t.Error("every card keeps its footer actions in the deck")
	}
	if !strings.Contains(deck, `class="markall fab"`) {
		t.Errorf("mark-all-read should float in a deck: %s", deck)
	}
	// The end of the deck says so and nothing more: where to go next is the chip
	// row's business now, not a link buried in an end state.
	if !strings.Contains(deck, `id="deckEnd">Deck's empty — that's every card.</div>`) {
		t.Errorf("expected a plain end state: %s", deck)
	}
	feed := renderPage(t, items, []string{"x", "reddit"}, nil, "following", "")
	if strings.Contains(feed, `class="deck"`) || strings.Contains(feed, `id="deckEnd"`) {
		t.Errorf("the scrolling feed should render no deck: %s", feed)
	}
	if !strings.Contains(feed, `data-swipe="false"`) {
		t.Errorf("the feed should tell its script swipe mode is off: %s", feed)
	}
}

func TestDeckNavigation(t *testing.T) {
	items := []core.Item{{App: "x", ID: "1", Title: "a"}, {App: "reddit", ID: "2", Title: "b"}}
	deck := renderInput(t, pageInput{
		items: items, total: len(items), apps: []string{"x", "reddit"}, now: time.Now(), swipe: true,
	})
	// The deck walks from one edge column, a column to a thumb. Both arrows are
	// drawn rather than typed: a text < is a mathematical sign, and these are
	// the controls a thumb spends the session on.
	if !strings.Contains(deck, `id="deckNav" class="deckctl"><button id="deckPrev" class="deckbtn" type="button" title="mark unread and show the previous item" aria-label="previous item"><svg`) ||
		!strings.Contains(deck, `<button id="deckNext" class="deckbtn" type="button" title="mark read and show the next item" aria-label="next item"><svg`) {
		t.Fatalf("expected the drawn edge column: %s", deck)
	}
	if strings.Contains(deck, `aria-label="previous item">&lt;`) {
		t.Error("the arrows should not be typed characters any more")
	}
	if !strings.Contains(deck, `.deckctl.atleft{left:max(-8px,calc(50% - 328px))}`) ||
		!strings.Contains(deck, `.deckctl.atright{right:max(-8px,calc(50% - 328px))}`) {
		t.Errorf("the column should sit at either edge: %s", deck)
	}
	if !strings.Contains(deck, `if(prevBtn) prevBtn.disabled = at === 0`) ||
		!strings.Contains(deck, `if (prevBtn) prevBtn.addEventListener('click', function(){ back(); })`) ||
		!strings.Contains(deck, `if (nextBtn) nextBtn.addEventListener('click', function(){ read(); })`) {
		t.Error("the pair should walk the deck, with previous dead on the first card")
	}
	// The footer's back button moved to the edge column, where its forward twin is.
	if strings.Contains(deck, `deckback`) {
		t.Error("the deck footer should no longer carry its own back button")
	}
	if strings.Contains(deck, `deck.addEventListener('pointerdown'`) {
		t.Error("the old card drag handler should stay gone")
	}
	if strings.Contains(deck, "classList.add('fly')") || strings.Contains(deck, ".deck .card.fly") {
		t.Error("the buttons should switch cards without the old swipe animation")
	}
	if !strings.Contains(deck, `return markFlights.then(function(){`) ||
		!strings.Contains(deck, `return fetch('/unmark', {method:'POST', body:fd})`) {
		t.Error("previous should wait for active reads, then restore the card to unread")
	}

	// A muted single tick keeps the bulk action available without competing with
	// the edge controls.
	if !strings.Contains(deck, `<path d="M5 12.5L10 17.5L19 6.5"/>`) {
		t.Errorf("expected the drawn single tick: %s", deck)
	}
	if !strings.Contains(deck, `box-shadow:0 6px 18px rgba(0,0,0,.3);color:var(--muted);opacity:.5;`) {
		t.Errorf("the deck's bulk action should use the muted colour at half opacity: %s", deck)
	}
	if !strings.Contains(deck, `title="mark all 2 items in this feed read"`) {
		t.Errorf("a wordless button still has to say what it does on a long press: %s", deck)
	}
	if !strings.Contains(deck, ".markall.fab#markAll{right:14px}") {
		t.Errorf("the bulk-read tick should remain in the lower-right corner: %s", deck)
	}
	if strings.Contains(deck, `id="markOne"`) || strings.Contains(deck, `.markall.fab#markOne`) {
		t.Error("the lower-left single-item tick should be removed")
	}

	feed := renderPage(t, items, []string{"x", "reddit"}, nil, "following", "")
	if strings.Contains(feed, `id="leftCard"`) || strings.Contains(feed, `id="rightCard"`) {
		t.Error("a scrolling feed should have no deck navigation")
	}
	if !strings.Contains(feed, "mark all 2 read") {
		t.Errorf("the feed's mark-all keeps its label: %s", feed)
	}
}

// x's For You is a source of its own now: swept into the backlog and drawn as a
// chip like every other, in black so the two x chips are told apart. What it used
// to be — a live scrape counted only on the page that fetched it, with no
// briefing and no bulk mark — is gone.
func TestForYouIsASourceLikeAnyOther(t *testing.T) {
	items := []core.Item{
		{App: "x", ID: "1", Title: "from someone you follow"},
		{App: xForYouApp, ID: "2", Title: "the algorithm's pick"},
	}
	apps := []string{"x", xForYouApp}
	feed := renderPage(t, items, apps, nil, "following", "")
	if !strings.Contains(feed, `href="/?app=xforyou" data-kind="app" data-key="xforyou" data-on="0"`) {
		t.Errorf("For You should be an app chip like the rest: %s", feed)
	}
	// Counted off the backlog, like any other source, and a status light with it.
	if !strings.Contains(feed, `style="background:#000000">𝕏</span><span class="fn ok">1</span>`) {
		t.Errorf("the For You chip should carry its own count: %s", feed)
	}
	// ...and it carries the sparkle, which is the point of caching it: the chip
	// names itself in words there, since both x chips wear the same glyph.
	if !strings.Contains(feed, `data-app="xforyou" data-says="x For You"`) {
		t.Errorf("For You should offer a briefing of its backlog: %s", feed)
	}
	if failed := renderPage(t, items, apps, []string{xForYouApp}, "following", ""); !strings.Contains(failed, `style="background:#000000">𝕏</span><span class="fn bad">1</span>`) {
		t.Errorf("a sweep that failed should say so in red: %s", failed)
	}

	// Picked, it is an ordinary pick: tapping the chip that is on hands the whole
	// list back, and the backlog behind it can be cleared in one tap.
	on := renderPage(t, items, apps, nil, "foryou", "")
	if !strings.Contains(on, `href="/" data-kind="app" data-key="xforyou" data-on="1"`) {
		t.Errorf("the picked For You chip should link back to the whole list: %s", on)
	}
	if !strings.Contains(on, `id="markAll"`) {
		t.Errorf("For You has a cached backlog to clear: %s", on)
	}
	// Its items are backlog, so reading one takes the header's count down with it.
	if strings.Contains(on, "x:foryou") {
		t.Errorf("nothing should still treat For You as a live round: %s", on)
	}
	// No x logged in and nothing of its cached: no For You chip.
	elsewhere := []core.Item{{App: "reddit", ID: "3", Title: "a post"}}
	if p := renderPage(t, elsewhere, []string{"reddit"}, nil, "following", ""); strings.Contains(p, `data-key="xforyou"`) {
		t.Errorf("no x, no For You chip: %s", p)
	}
}

// Following a link that refetches covers the page it left behind.
func TestLoadingCover(t *testing.T) {
	p := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x"}, nil, "following", "")
	if !strings.Contains(p, `id="loading" class="loading hid"`) {
		t.Errorf("expected a hidden loading cover: %s", p)
	}
}

func TestSavedViewNeverSwipes(t *testing.T) {
	in := pageInput{items: []core.Item{{App: "x", ID: "1", Title: "a"}}, now: time.Now(), savedView: true, swipe: true}
	if buildPageData(in).Swipe {
		t.Error("the saved list is for re-reading, so it stays a scrolling list")
	}
}

func TestRenderCardShareButton(t *testing.T) {
	it := core.Item{App: "x", ID: "1", Title: "hello", Body: "hello", Source: "@a", URL: "https://x.com/a/status/1", Age: "1m"}
	if out := renderCard(t, it); !strings.Contains(out, `class="share"`) {
		t.Fatalf("expected a share button in the footer: %s", out)
	}
}

func TestRenderPageMarkAll(t *testing.T) {
	with := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}, {App: "reddit", ID: "2", Title: "b"}}, []string{"x", "reddit"}, nil, "following", "")
	if !strings.Contains(with, `id="markAll"`) {
		t.Fatal("expected mark-all-read button when there are items")
	}
	without := renderPage(t, nil, []string{"x"}, nil, "following", "")
	if strings.Contains(without, "mark all read") {
		t.Fatal("mark-all-read should be absent when the feed is empty")
	}
	// The 'all' wordmark is removed.
	if strings.Contains(with, "<h1>all</h1>") {
		t.Fatal("expected the 'all' title to be removed")
	}
}

func TestRenderPageWarn(t *testing.T) {
	p := renderPage(t, nil, []string{"inoreader"}, []string{"inoreader"}, "following", "Inoreader session is stale — re-run `tui inoreader --auth`.")
	if !strings.Contains(p, "session is stale") || !strings.Contains(p, `class="warn"`) {
		t.Fatalf("expected a warn banner: %s", p)
	}
	// No warning message → no banner.
	p2 := renderPage(t, nil, []string{"x"}, nil, "following", "")
	if strings.Contains(p2, `class="warn"`) {
		t.Fatal("warn banner should be absent when there's no warning")
	}
}

func TestLinkify(t *testing.T) {
	cases := []struct{ in, wantSub string }{
		// A bare URL on its own line becomes a clickable link.
		{"https://preview.redd.it/wtlijoe96phh1.png?width=964", `href="https://preview.redd.it/wtlijoe96phh1.png?width=964"`},
		// Multiple URLs each link, separated by the newlines.
		{"https://a.example/1\nhttps://b.example/2\n", "https://b.example/2"},
		// Surrounding prose is kept and links are inserted around it.
		{"see https://x.com/oops.<b>x</b>", `see <a class="link"`},
	}
	for _, c := range cases {
		out := linkify(c.in)
		if !strings.Contains(out, c.wantSub) {
			t.Errorf("linkify(%q) missing %q -> %s", c.in, c.wantSub, out)
		}
	}
	// Prose after a URL is still escaped (no injection).
	if out := linkify("https://x.com/a <b>hi</b>"); !strings.Contains(out, "&lt;b&gt;") {
		t.Fatalf("linkify must escape prose after a URL: %s", out)
	}
	// No URLs -> no links.
	if out := linkify("plain text with no links"); strings.Contains(out, "<a ") {
		t.Fatalf("no URLs should produce no links: %s", out)
	}
}

func TestLinkifyMarkdownLink(t *testing.T) {
	in := `website: [https://coveryourtracks.eff.org/](https://coveryourtracks.eff.org/), firefox`
	out := linkify(in)
	if !strings.Contains(out, `href="https://coveryourtracks.eff.org/"`) {
		t.Fatalf("markdown destination was not linked: %s", out)
	}
	if strings.Count(out, `<a class="link"`) != 1 {
		t.Fatalf("markdown link rendered as more than one anchor: %s", out)
	}
	if strings.Contains(out, `](`) {
		t.Fatalf("markdown syntax leaked into the page: %s", out)
	}
	safe := linkify(`[<b>unsafe</b>](https://example.com/?a=1&b=2)`)
	if !strings.Contains(safe, `&lt;b&gt;unsafe&lt;/b&gt;`) || !strings.Contains(safe, `a=1&amp;b=2`) {
		t.Fatalf("markdown link was not escaped: %s", safe)
	}
}

func TestLinkifyMarkdownTable(t *testing.T) {
	in := `|Dimension|Opus 4.6|Opus 4.7|Opus 5|
|:-|:-|:-|:-|
|Tooling commits scanned|\~60|\~50 (via fork)|145 (direct)|
|Findings|**15**|9|7 + opinion|
|Source|[report](https://example.com/?a=1&b=2)|plain|` + "`code`" + `|`
	out := linkify(in)
	for _, want := range []string{
		`<div class="table-scroll"><table>`, "<thead>", "<tbody>", `<th style="text-align:left">Dimension</th>`,
		`<td style="text-align:left">~60</td>`, "<strong>15</strong>", "<code>code</code>",
		`class="link" href="https://example.com/?a=1&amp;b=2" target="_blank"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("Markdown table missing %q: %s", want, out)
		}
	}
	if strings.Contains(out, "|:-|") {
		t.Fatalf("table delimiter leaked into rendered output: %s", out)
	}
}

func TestRenderPageEmptyAndNote(t *testing.T) {
	// No authed apps: the page tells the user to log in.
	p := renderPage(t, nil, nil, nil, "following", "")
	if !strings.Contains(p, "No reader app is logged in") {
		t.Fatal("expected login note, got: " + p)
	}
	// The sort toggle is gone; the order is the server's business.
	if strings.Contains(p, "sortbar") {
		t.Fatal("the sort row should not be rendered: " + p)
	}
	// Authed but zero items: inbox zero.
	p2 := renderPage(t, nil, []string{"x"}, nil, "following", "")
	if !strings.Contains(p2, "Inbox zero") {
		t.Fatal("expected inbox-zero message")
	}
}

// A source chip's count is that service's status light: green when the last
// sweep of it worked, red when it didn't and the number is therefore stale.
func TestSourceChipCarriesServiceHealth(t *testing.T) {
	p := renderPage(t,
		[]core.Item{{App: "x", ID: "1", Title: "a"}, {App: "reddit", ID: "2", Title: "b"}},
		[]string{"x", "reddit"}, []string{"reddit"}, "following", "")
	if !strings.Contains(p, `title="x: live"`) || !strings.Contains(p, `class="fn ok">1<`) {
		t.Fatal("expected a green count on the healthy service's chip: " + p)
	}
	if !strings.Contains(p, `title="reddit: failed to load"`) || !strings.Contains(p, `class="fn bad">1<`) {
		t.Fatal("expected a red count on the failed service's chip: " + p)
	}

	// A service that failed has nothing on the page, and is exactly the one
	// worth seeing: it still gets a chip, reading zero, in red.
	p = renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x", "folo"}, []string{"folo"}, "following", "")
	if !strings.Contains(p, `data-key="folo"`) || !strings.Contains(p, `class="fn bad">0<`) {
		t.Fatal("a service with nothing to show should still report itself: " + p)
	}

	// No logged-in services: nothing to draw.
	// (The row is still there for the saved, skipped and blocked chips.)
	if strings.Contains(renderPage(t, nil, nil, nil, "following", ""), `data-kind="`) {
		t.Fatal("no logged-in service means no chips")
	}

	// Items cached before a logout are still items to filter by, so their app
	// keeps a chip — just without a status, having no session to report on.
	p = renderPage(t,
		[]core.Item{{App: "x", ID: "1", Title: "a"}, {App: "douban", ID: "2", Title: "b"}},
		[]string{"x"}, nil, "following", "")
	if !strings.Contains(p, `data-kind="app" data-key="douban" data-on="0">`) {
		t.Fatal("a logged-out app with cached items should keep its chip: " + p)
	}
	if strings.Contains(p, `title="douban: live"`) {
		t.Fatal("a logged-out app has no session to call live: " + p)
	}

	// The saved list is read off disk: no service to be up or down, so its
	// chips carry no state at all.
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	now := time.Now()
	for _, it := range []core.Item{
		{App: "x", ID: "1", Title: "a"},
		{App: "reddit", ID: "2", Title: "b"},
	} {
		if err := store.add(it, now); err != nil {
			t.Fatal(err)
		}
	}
	saved := renderSavedPage(t, store)
	if !strings.Contains(saved, `data-kind="app" data-key="x"`) {
		t.Fatal("the saved list still gets source chips: " + saved)
	}
	if strings.Contains(saved, `class="fn ok"`) || strings.Contains(saved, `class="fn bad"`) {
		t.Fatal("a saved-list chip has no service health to report: " + saved)
	}
}

// The chip row is one wrapping line of chips: a nested flex box per group broke
// the line at the group boundary and left the rest of it empty.
func TestChipGroupsShareOneRow(t *testing.T) {
	p := renderPage(t,
		[]core.Item{{App: "x", ID: "1", Title: "a"}, {App: "x", ID: "2", Title: "b", Audio: "https://ex.com/e.mp3"}},
		[]string{"x"}, nil, "following", "")
	if !strings.Contains(p, ".fgroup{display:contents}") {
		t.Error("groups should not be flex boxes of their own")
	}
	if !strings.Contains(p, ".fgroup+.fgroup>.fchip:first-child{margin-left:8px}") {
		t.Error("a later group needs its gap on its first chip, not on the group box")
	}
	// Both groups are there to share the row: two types on this page.
	if !strings.Contains(p, `data-kind="type" data-key="audio"`) {
		t.Fatal("expected the type group alongside the source group: " + p)
	}
}

func TestDeckKeyboardNavigation(t *testing.T) {
	p := renderSwipePage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, "x")
	if !strings.Contains(p, `if (k === 'ArrowLeft'){ e.preventDefault(); back(); }`) {
		t.Error("left should restore the previous item to unread")
	}
	if !strings.Contains(p, `else if (k === 'ArrowRight'){ e.preventDefault(); read(); }`) {
		t.Error("right should mark read and advance")
	}
	if strings.Contains(p, `k === 'ArrowLeft' || k === 'h'`) || strings.Contains(p, `k === 'ArrowRight' || k === 'l'`) {
		t.Error("web h/l bindings should stay out of the arrow-only mapping")
	}
}

// A read that never reached the server leaves the page lying to you: the card
// is greyed and off the counts, the server still has it unread. Dealing on from
// there only widens the gap, so the page repairs itself — one retry for a blip,
// then a reload, which comes back as whatever the server actually has.
func TestALostReadResyncs(t *testing.T) {
	p := renderSwipePage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, "x")
	// The ids stay queued: the retry needs something to send.
	if !strings.Contains(p, `pending[app] = ids.concat(pending[app]); failed = true; }`) {
		t.Error("a failed mark should go back on the queue, not be dropped")
	}
	if !strings.Contains(p, "Promise.all(calls).then(function(){ if(failed) resync(); })") {
		t.Error("a flush that lost a mark should resync")
	}
	// Retry once, reload after that — not the other way round, or a dropped
	// packet mid-swipe would throw the deck away.
	if !strings.Contains(p, "flushTimer = setTimeout(flushPending, 1500)") {
		t.Error("the first failure should retry, not reload")
	}
	if !strings.Contains(p, "location.reload();\n}") {
		t.Error("a second failure should reload")
	}
	// Marking read again after a recovery gets its own retry.
	if !strings.Contains(p, "decFeedCount(ids.length); decBulkCount(ids.length); retried = false;") {
		t.Error("a landed mark should clear the retry, so the next blip gets one too")
	}
	// A page that reloads under you should say why, once, in passing.
	if !strings.Contains(p, `sessionStorage.setItem('tui:resync', '1')`) ||
		!strings.Contains(p, `toast("reloaded: the server didn't take some reads")`) {
		t.Error("the fresh page should explain the reload")
	}
	// A hung request is the quiet version of a refused one.
	if !strings.Contains(p, "AbortSignal.timeout") {
		t.Error("a mark that never answers should time out so the resync happens")
	}
}

// A swiped card starts where the chips end. Centring it in the leftover
// viewport put a short card a long way down and moved every card as the next
// one's height changed.
func TestDeckIsNotCentred(t *testing.T) {
	p := renderSwipePage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, "x")
	if strings.Contains(p, "100dvh") {
		t.Error("the deck should not reserve a viewport's worth of height to centre in")
	}
	if strings.Contains(p, "margin:auto 0") {
		t.Error("the deck should be top-aligned, not centred")
	}
	if !strings.Contains(p, ".deckwrap .deck{width:100%;min-width:0}") {
		t.Error("the deck should still fill the width")
	}
}

// Reading takes the chip counts down with the header's, so a chip never claims
// more than it would leave.
func TestChipCountsFollowReading(t *testing.T) {
	p := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x"}, nil, "following", "")
	if !strings.Contains(p, "function recountChips()") {
		t.Error("expected the chip recount")
	}
	if !strings.Contains(p, "scheduleRecount();") {
		t.Error("marking a card read should schedule a recount")
	}
	if !strings.Contains(p, "article.card.read") || !strings.Contains(p, "base - off") {
		t.Error("the recount should subtract this window's reads from server totals")
	}
	if strings.Contains(p, "n.textContent = unread.length") || strings.Contains(p, "var byApp =") {
		t.Error("chip totals must never be rebuilt from the client window")
	}
}

// The page is served from the backlog cache, so it says how old that is. The
// unread count opens browser-local settings; background sweeps own fetching.
func TestRenderPageFreshness(t *testing.T) {
	p := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x"}, nil, "following", "")
	if !strings.Contains(p, `id="settingsOpen"`) || !strings.Contains(p, `id="settingsdlg"`) {
		t.Fatal("expected the count to open settings: " + p)
	}
	if strings.Contains(p, `fetch('/refresh'`) || strings.Contains(p, `id="refresh"`) {
		t.Fatal("the count should no longer trigger a fetch: " + p)
	}
	if !strings.Contains(p, `<span>place deck card controls on left</span><input id="controlsLeft" type="checkbox">`) ||
		!strings.Contains(p, `localStorage.setItem('tui:deck-controls-left', CONTROLS_LEFT ? '1' : '0')`) ||
		!strings.Contains(p, `nav.classList.toggle('atleft', CONTROLS_LEFT); nav.classList.toggle('atright', !CONTROLS_LEFT);`) ||
		!strings.Contains(p, `settingsDlg.showModal()`) {
		t.Fatal("the native settings dialog should persist the chosen edge: " + p)
	}
	// The age is in the settings dialog rather than the header row, which is
	// four links wide on a phone and had no room for a fifth thing.
	if !strings.Contains(p, `<div class="settingnote">last fetch: <span id="upd">just now</span>`) {
		t.Fatal("expected the freshness label in settings: " + p)
	}

	// A sweep in flight says so rather than showing an age about to change.
	in := pageInput{
		items: []core.Item{{App: "x", ID: "1", Title: "a"}}, total: 1,
		apps: []string{"x"}, now: time.Now(),
		updated: time.Now().Add(-9 * time.Minute), fetching: true,
	}
	if got := renderInput(t, in); !strings.Contains(got, `id="upd">happening now`) {
		t.Fatal("a sweep in flight should say so: " + got)
	}

	// Nothing swept yet (a cold cache): no age to state.
	in.updated, in.fetching = time.Time{}, false
	if got := renderInput(t, in); strings.Contains(got, `id="upd"`) {
		t.Fatal("a never-swept cache has no age to show: " + got)
	}
}

// A page carries a window of the backlog, but mark-all names and clears the
// complete server-side selection.
func TestRenderPageWindowedBacklog(t *testing.T) {
	items := []core.Item{{App: "x", ID: "1", Title: "a"}, {App: "x", ID: "2", Title: "b"}}
	deep := feedTally{apps: map[string]int{"x": 812}, types: map[string]int{"text": 812}}
	in := pageInput{items: items, total: 812, apps: []string{"x"}, now: time.Now(), tally: &deep, updated: time.Now()}
	p := renderInput(t, in)
	if !strings.Contains(p, `<span>all</span><span class="fn">812</span>`) {
		t.Fatal("the count is the whole backlog, not the window: " + p)
	}
	if !strings.Contains(p, `data-more="true"`) || !strings.Contains(p, `data-total="812"`) || !strings.Contains(p, `mark all 812 read`) {
		t.Fatal("expected mark-all to describe the complete backlog: " + p)
	}
	if strings.Contains(p, `id="markn"`) || strings.Contains(p, "more behind") || strings.Contains(p, "function relabelMarkAll()") {
		t.Fatal("mark-all should not be derived from the client window: " + p)
	}

	in.total = len(items)
	p = renderInput(t, in)
	if !strings.Contains(p, `data-more="false"`) || !strings.Contains(p, `data-total="2"`) || !strings.Contains(p, `mark all 2 read`) {
		t.Fatal("expected the unwindowed mark-all button: " + p)
	}
}

// A chip is a link, so tapping one leaves the page — which is exactly when a
// mark that hasn't reached the server yet would be lost. The click is
// intercepted so the queue goes first.
func TestChipTapFlushesBeforeLeaving(t *testing.T) {
	p := renderPage(t,
		[]core.Item{{App: "x", ID: "1", Title: "a"}, {App: "reddit", ID: "2", Title: "b"}},
		[]string{"x", "reddit"}, nil, "following", "")
	if !strings.Contains(p, "flushPending().then(function(){ location.assign(href); })") {
		t.Error("a chip should flush pending marks and then navigate")
	}
	if !strings.Contains(p, "var flight = Promise.all(calls)") || !strings.Contains(p, "return flight;") {
		t.Error("flushPending has to be awaitable for that to be safe")
	}
}

// A capped count is short of the truth (a drain stopped at its round cap), so
// it renders the way the picker's does: "N+".
func TestRenderPageCappedCount(t *testing.T) {
	deep := feedTally{apps: map[string]int{"inoreader": 400}, types: map[string]int{"text": 400}}
	in := pageInput{
		items: []core.Item{{App: "inoreader", ID: "1", Title: "a"}}, total: 400,
		apps: []string{"inoreader"}, now: time.Now(), tally: &deep,
		updated: time.Now(), capped: true,
	}
	if got := renderInput(t, in); !strings.Contains(got, `<span class="fn">400+</span>`) {
		t.Fatal("expected a capped count: " + got)
	}
}

// A bilibili post carries only a watch page: the player is this server's own
// route, which resolves the stream when it is first asked for.
func TestRenderCardBilibiliVideo(t *testing.T) {
	it := core.Item{
		App: "bilibili", ID: "1000000000000000001",
		Title:   "我做了一个东西",
		Body:    "花了三个月做这个",
		Source:  "何同学 · 1.2万播放",
		URL:     "https://www.bilibili.com/video/BV1GJ411x7h7",
		Poster:  "https://i2.hdslb.com/bfs/archive/cover.jpg",
		VidSecs: 754,
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `src="/bili?id=BV1GJ411x7h7"`) {
		t.Fatalf("expected the player to point at the bilibili route: %s", out)
	}
	if !strings.Contains(out, `poster="https://i2.hdslb.com/bfs/archive/cover.jpg"`) || !strings.Contains(out, `<span class="vlen">12:34</span>`) {
		t.Fatalf("the cover and the running time come from the feed: %s", out)
	}
	if !strings.Contains(out, `href="/bili?id=BV1GJ411x7h7&amp;dl=1"`) {
		t.Fatalf("keep should ask the same route for an attachment: %s", out)
	}
	if strings.Contains(out, "/dl?") {
		t.Fatalf("nothing here is a direct mp4 for the /dl proxy: %s", out)
	}
	if !strings.Contains(out, `data-type="video"`) {
		t.Fatalf("the saved list should be able to slice it as a video: %s", out)
	}
	if strings.Contains(out, `class="rgv"`) {
		t.Fatalf("a bilibili card is not a redgifs card: %s", out)
	}

	// A series episode names no bvid, so there is nothing to resolve and the card
	// stays a link out.
	it.URL = "https://www.bilibili.com/bangumi/play/ep123456"
	if out = renderCard(t, it); strings.Contains(out, "<video") || strings.Contains(out, "/bili?") {
		t.Fatalf("a bvid-less post should offer no player: %s", out)
	}
}

func TestRenderCardVideo(t *testing.T) {
	it := core.Item{
		App: "x", ID: "50", Title: "watch this", Body: "watch this",
		Source: "@vera", URL: "https://x.com/vera/status/50",
		Video:   "https://video.twimg.com/ext_tw_video/50/pu/vid/avc1/720x1280/high.mp4",
		Poster:  "https://pbs.twimg.com/ext_tw_video_thumb/50/pu/img/poster.jpg",
		VidSecs: 95,
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `<video class="vid"`) || !strings.Contains(out, `src="https://video.twimg.com/ext_tw_video/50/pu/vid/avc1/720x1280/high.mp4"`) {
		t.Fatalf("expected an inline video player: %s", out)
	}
	if !strings.Contains(out, `poster="https://pbs.twimg.com/ext_tw_video_thumb/50/pu/img/poster.jpg"`) {
		t.Fatalf("expected the poster frame: %s", out)
	}
	// Footer gains the video controls: speed + mute toggles and a save link
	// through the /dl proxy.
	if !strings.Contains(out, `class="speed"`) || !strings.Contains(out, `class="mute"`) || !strings.Contains(out, `class="rot"`) {
		t.Fatalf("expected speed, mute, and rotate controls: %s", out)
	}
	if !strings.Contains(out, `href="/dl?n=x-50.mp4&amp;u=https%3A%2F%2Fvideo.twimg.com`) {
		t.Fatalf("expected a /dl download link: %s", out)
	}
	// Download is 'keep', so it doesn't read as a second copy of the star button.
	if !strings.Contains(out, "<span>keep</span>") || strings.Count(out, ">save</button>") != 1 {
		t.Fatalf("the download link must not also be labelled save: %s", out)
	}
	// Repeat is the last of the footer's actions, and off until asked for.
	if !strings.Contains(out, `<button class="loop" type="button" data-on="0"`) {
		t.Fatalf("expected a loop toggle, off by default: %s", out)
	}
	if !strings.Contains(out, `>loop</button></div></article>`) {
		t.Fatalf("loop should come last in the footer: %s", out)
	}
	if strings.Contains(out, `class="tagrows"`) {
		t.Fatalf("card should not include the retired tag prototype: %s", out)
	}
	// No video -> no player, no controls.
	it.Video, it.Poster = "", ""
	out = renderCard(t, it)
	if strings.Contains(out, "<video") || strings.Contains(out, `class="speed"`) || strings.Contains(out, "/dl?") {
		t.Fatal("player and controls should be absent without a video")
	}
	if strings.Contains(out, `class="loop"`) {
		t.Fatal("nothing to repeat without a video")
	}
}

// A redgifs link post has nothing playable in the feed JSON, so the card offers
// a video button instead of a player: the stream is resolved only when tapped.
func TestRenderCardRedgif(t *testing.T) {
	it := core.Item{
		App: "reddit", ID: "1abc", Title: "massage day",
		Source: "r/jav", Author: "someone",
		URL:    "https://www.redgifs.com/watch/ElementaryHoarseFlea",
		Images: []string{"https://preview.redd.it/abc.jpg"},
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `<button class="rgv" type="button" data-on="0" data-id="elementaryhoarseflea"`) {
		t.Fatalf("expected the footer video button, off until tapped: %s", out)
	}
	if !strings.Contains(out, `href="https://old.reddit.com/comments/1abc/"`) {
		t.Fatalf("expected the footer to open the reddit post: %s", out)
	}
	if strings.Contains(out, `href="https://www.redgifs.com/watch/ElementaryHoarseFlea"`) {
		t.Fatalf("redgifs should only provide the inline video, not the open target: %s", out)
	}
	// Nothing plays yet, so none of the player controls are rendered: the button
	// brings them along when it swaps itself for the player.
	if strings.Contains(out, "<video") || strings.Contains(out, `class="speed"`) {
		t.Fatalf("no player until the button is tapped: %s", out)
	}

	// The link can also sit in the body of a self post.
	it.URL = "https://old.reddit.com/r/jav/comments/1abc/massage_day/"
	it.Body = "mirror: https://redgifs.com/ifr/elementaryhoarseflea"
	if out := renderCard(t, it); !strings.Contains(out, `data-id="elementaryhoarseflea"`) {
		t.Fatalf("a redgifs link in the body should offer the same button: %s", out)
	}

	// Any other link is left alone.
	it.Body = "see https://example.com/watch/nothing"
	if out := renderCard(t, it); strings.Contains(out, `class="rgv"`) {
		t.Fatalf("only redgifs links get the button: %s", out)
	}
}

func TestRedgifID(t *testing.T) {
	cases := map[string]string{
		"https://www.redgifs.com/watch/elementaryhoarseflea":       "elementaryhoarseflea",
		"https://redgifs.com/watch/ElementaryHoarseFlea":           "elementaryhoarseflea",
		"https://v3.redgifs.com/watch/abc?rel=user%3Asomeone":      "abc",
		"http://www.redgifs.com/ifr/elementaryhoarseflea":          "elementaryhoarseflea",
		"look at https://www.redgifs.com/watch/somename, it's ok":  "somename",
		"https://www.redgifs.com/users/someone":                    "",
		"https://notredgifs.example.com/watch/elementaryhoarsefle": "",
		"https://media.redgifs.com/ElementaryHoarseFlea.mp4":       "",
	}
	for in, want := range cases {
		if got := redgifID(in); got != want {
			t.Errorf("redgifID(%q) = %q, want %q", in, got, want)
		}
	}
	// The first link on the card wins; blank texts are skipped.
	if got := redgifID("", "", "https://www.redgifs.com/watch/first and https://www.redgifs.com/watch/second"); got != "first" {
		t.Errorf("got %q, want the first clip linked", got)
	}
}

func TestRenderCardAudio(t *testing.T) {
	it := core.Item{
		App: "inoreader", ID: "77", Title: "Why Adults Are Getting Cancer at a Younger Age",
		Body: "Show notes", Source: "The Daily", URL: "https://ex.com/thedaily",
		Audio: "https://dts.podtrac.com/redirect.mp3/x/default.mp3?aid=rss_feed",
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `<audio class="aud" controls preload="metadata" src="https://dts.podtrac.com/redirect.mp3/x/default.mp3?aid=rss_feed"`) {
		t.Fatalf("expected an inline audio player: %s", out)
	}
	// An episode plays at the shared 2× like any other player, and carries the
	// mute toggle for the same reason a video does: the setting starts every
	// player silent, and this is how one of them is given its voice back. No
	// rotate, though, and no /dl, which only x's video CDN is allowed through.
	if !strings.Contains(out, `class="speed"`) {
		t.Fatalf("expected the speed control: %s", out)
	}
	if !strings.Contains(out, `class="mute"`) {
		t.Fatalf("expected the mute toggle: %s", out)
	}
	if strings.Contains(out, `class="rot"`) || strings.Contains(out, "/dl?") {
		t.Fatalf("audio should carry no rotate or download: %s", out)
	}
	if strings.Contains(out, `class="loop"`) {
		t.Fatalf("an episode is not something to repeat: %s", out)
	}
	// No episode -> no player, no controls.
	it.Audio = ""
	if out := renderCard(t, it); strings.Contains(out, "<audio") || strings.Contains(out, `class="speed"`) {
		t.Fatalf("player and controls should be absent without audio: %s", out)
	}
}

// A podcast item that also has a video keeps the full video control set, with
// one speed button driving both players.
func TestRenderCardAudioAndVideoShareOneSpeed(t *testing.T) {
	it := core.Item{
		App: "inoreader", ID: "78", Title: "both", Body: "both", Source: "feed",
		Video: "https://video.twimg.com/ext_tw_video/78/high.mp4",
		Audio: "https://ex.com/ep.mp3",
	}
	out := renderCard(t, it)
	if strings.Count(out, `class="speed"`) != 1 {
		t.Errorf("speed is global, so one button: %s", out)
	}
	if !strings.Contains(out, `class="mute"`) || !strings.Contains(out, `class="rot"`) {
		t.Errorf("the video's own controls must survive: %s", out)
	}
}

func TestRenderCardVideoLength(t *testing.T) {
	it := core.Item{
		App: "x", ID: "50", Title: "watch this", Body: "watch this", Source: "@vera",
		Video:   "https://video.twimg.com/ext_tw_video/50/high.mp4",
		Poster:  "https://pbs.twimg.com/ext_tw_video_thumb/50/poster.jpg",
		VidSecs: 95,
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `<span class="vlen">1:35</span>`) {
		t.Fatalf("expected a length badge over the poster: %s", out)
	}
	// A quoted post's player carries its own badge.
	it.Quote = &core.Quote{Source: "@eve", Video: "https://video.twimg.com/ext_tw_video/30/q.mp4", VidSecs: 12}
	if out := renderCard(t, it); !strings.Contains(out, `<span class="vlen">0:12</span>`) {
		t.Errorf("expected a badge on the quoted video too: %s", out)
	}

	// Unknown length -> no badge at all, rather than a wrong 0:00.
	it.Quote, it.VidSecs = nil, 0
	if out := renderCard(t, it); strings.Contains(out, "vlen") {
		t.Errorf("no duration should mean no badge: %s", out)
	}
}

func TestVidLen(t *testing.T) {
	cases := []struct {
		secs int
		want string
	}{
		{0, ""}, {-3, ""}, {7, "0:07"}, {60, "1:00"}, {95, "1:35"},
		{600, "10:00"}, {3600, "1:00:00"}, {3903, "1:05:03"},
	}
	for _, c := range cases {
		if got := vidLen(c.secs); got != c.want {
			t.Errorf("vidLen(%d) = %q, want %q", c.secs, got, c.want)
		}
	}
}

func TestRenderCardQuote(t *testing.T) {
	it := core.Item{
		App: "x", ID: "3", Title: "see this", Body: "see this",
		Source: "@dave", URL: "https://x.com/dave/status/3", Age: "2h",
		Quote: &core.Quote{
			Source: "@eve", Author: "Eve", Text: "the <quoted> post",
			URL: "https://x.com/eve/status/30",
		},
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `class="quote"`) {
		t.Fatalf("expected an embedded quote block: %s", out)
	}
	if !strings.Contains(out, "@eve") || !strings.Contains(out, "Eve") {
		t.Errorf("quote should show its own author: %s", out)
	}
	if !strings.Contains(out, `href="https://x.com/eve/status/30"`) {
		t.Errorf("quote handle should link to the quoted post: %s", out)
	}
	if !strings.Contains(out, "the &lt;quoted&gt; post") {
		t.Errorf("quote text must be escaped: %s", out)
	}
	// The parent's own text is not repeated inside the quote box, and a short
	// quote needs no expand toggle.
	if strings.Contains(out, "quoting @eve") {
		t.Errorf("the quote must not also be appended to the body: %s", out)
	}
	if strings.Contains(out, `class="expand`) || strings.Contains(out, `class="rest"`) {
		t.Errorf("a short post + short quote needs no expand toggle: %s", out)
	}

	// A long quote alone is enough to earn the expand toggle: the count in the
	// quote's own text expands the card, and the quote gets its own
	// preview/full pair so expanding reveals all of it.
	it.Quote.Text = strings.Repeat("word ", 100)
	out = renderCard(t, it)
	if !strings.Contains(out, `class="rest"`) {
		t.Errorf("a clipped quote should offer its own expand control: %s", out)
	}
	if !strings.Contains(out, `class="expand hid"`) {
		t.Errorf("a clipped quote should get the footer collapse button: %s", out)
	}
	if strings.Count(out, `class="full hid"`) != 2 {
		t.Errorf("expected a full panel for both the body and the quote: %s", out)
	}

	// No quote -> no quote block.
	it.Quote = nil
	if out := renderCard(t, it); strings.Contains(out, `class="quote"`) {
		t.Errorf("quote block should be absent without a quote: %s", out)
	}
}

// doubanio serves a picture only to a request whose Referer is a douban page,
// which the browser cannot produce, so those images load through /img while
// every other host is fetched straight from the source.
func TestRenderCardImageProxy(t *testing.T) {
	it := core.Item{
		App: "douban", ID: "chart:36808876", Title: "#1 ↑ 奥德赛", Body: "8.3 ★",
		Source: "一周口碑电影榜",
		Images: []string{"https://img9.doubanio.com/view/photo/m/public/p2933569626.jpg"},
		Quote:  &core.Quote{Source: "好讨厌平台", Images: []string{"https://img9.doubanio.com/view/group_topic/l/public/p742204311.jpg"}},
	}
	out := renderCard(t, it)
	// the card's own picture and the embed's both route through the server
	if strings.Count(out, `data-src="/img?u=https%3A%2F%2Fimg9.doubanio.com`) != 2 {
		t.Errorf("douban images should load through /img: %s", out)
	}
	if strings.Contains(out, `data-src="https://img9.doubanio.com`) {
		t.Errorf("no douban image should be requested by the browser: %s", out)
	}

	it.Quote = nil
	it.App, it.Images = "x", []string{"https://pbs.twimg.com/media/one.jpg"}
	if out := renderCard(t, it); !strings.Contains(out, `data-src="https://pbs.twimg.com/media/one.jpg"`) {
		t.Errorf("a host that serves the browser directly is not proxied: %s", out)
	}
}

// The proxy exists to look like the page load it stands in for. doubanio
// answers 418 to a request with no Referer, and 418 again to Go's own user
// agent, so a picture that arrives with either missing never renders.
func TestImageRequestHeaders(t *testing.T) {
	u, err := parseImageURL("https://img9.doubanio.com/view/status/small/public/x.jpg")
	if err != nil {
		t.Fatal(err)
	}
	req, err := imageRequest(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Referer"); !strings.Contains(got, "douban.com") {
		t.Errorf("Referer = %q, want a douban page", got)
	}
	ua := req.Header.Get("User-Agent")
	if !strings.HasPrefix(ua, "Mozilla/") {
		t.Errorf("User-Agent = %q, want a browser's", ua)
	}
	if strings.Contains(ua, "Go-http-client") {
		t.Errorf("User-Agent = %q; douban turns Go's own away", ua)
	}
}

// /img must not become an open proxy for anything on the internet.
func TestParseImageURL(t *testing.T) {
	ok := []string{
		"https://img9.doubanio.com/view/photo/m/public/p1.jpg",
		"https://img3.doubanio.com/view/status/small/public/x.jpg",
	}
	for _, u := range ok {
		if _, err := parseImageURL(u); err != nil {
			t.Errorf("parseImageURL(%q) = %v, want it admitted", u, err)
		}
	}
	bad := []string{
		"",
		"http://img9.doubanio.com/p.jpg", // plaintext
		"https://evil.com/p.jpg",         // another host
		"https://img9.doubanio.com.evil.com/p.jpg",            // suffix lookalike
		"https://evil.com/?x=https://img9.doubanio.com/p.jpg", // the real host in a query
		"file:///etc/passwd",
		"https://127.0.0.1/p.jpg",
	}
	for _, u := range bad {
		if _, err := parseImageURL(u); err == nil {
			t.Errorf("parseImageURL(%q) was admitted; it must be refused", u)
		}
	}
}

// A douban reshare embeds the discussion it passed along, so the box is not
// x's alone: the headline links out and the cover hides behind the same toggle.
func TestRenderCardEmbedNonX(t *testing.T) {
	it := core.Item{
		App: "douban", ID: "9457779094", Title: "。。。", Body: "。。。",
		Source: "竹子哟竹子✨ 转发了 生活组 的讨论", Age: "1h",
		URL: "https://www.douban.com/people/2298386/status/9457779094/",
		Quote: &core.Quote{
			Source: "好讨厌平台", Text: "我们在抖音上卖东西，平台抽佣8%，",
			URL:    "https://douc.cc/8wFqXD",
			Images: []string{"https://img9.doubanio.com/view/status/small/public/iLZUXK.jpg"},
		},
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `class="quote"`) {
		t.Fatalf("expected the embedded post block: %s", out)
	}
	if !strings.Contains(out, `href="https://douc.cc/8wFqXD"`) || !strings.Contains(out, "好讨厌平台 ↗") {
		t.Errorf("the discussion headline should link out: %s", out)
	}
	if !strings.Contains(out, `data-src="/img?u=https%3A%2F%2Fimg9.doubanio.com%2Fview%2Fstatus%2Fsmall%2Fpublic%2FiLZUXK.jpg"`) {
		t.Errorf("the embedded cover should be lazy-loaded inside the box: %s", out)
	}
	if !strings.Contains(out, `<button class="img"`) {
		t.Errorf("an embed-only image still needs the footer toggle: %s", out)
	}
}

func TestRenderCardQuoteVideo(t *testing.T) {
	it := core.Item{
		App: "x", ID: "3", Title: "see this", Body: "see this",
		Source: "@dave", URL: "https://x.com/dave/status/3",
		Quote: &core.Quote{
			Source: "@eve", Text: "watch",
			Video:  "https://video.twimg.com/ext_tw_video/30/quoted.mp4",
			Poster: "https://pbs.twimg.com/ext_tw_video_thumb/30/poster.jpg",
		},
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `src="https://video.twimg.com/ext_tw_video/30/quoted.mp4"`) {
		t.Fatalf("expected a player for the quoted post's video: %s", out)
	}
	// The shared playback controls appear even though the parent has no video.
	if !strings.Contains(out, `class="speed"`) || !strings.Contains(out, `class="rot"`) {
		t.Errorf("expected the video controls for a quote-only video: %s", out)
	}
	if !strings.Contains(out, `href="/dl?n=x-3-quote.mp4&amp;u=https%3A%2F%2Fvideo.twimg.com`) {
		t.Errorf("expected a /dl link for the quoted video: %s", out)
	}
	if !strings.Contains(out, "<span>keep</span>") {
		t.Errorf("the quoted video download should be labelled keep: %s", out)
	}
	// The parent has no video of its own, so no parent download link.
	if strings.Contains(out, "/dl?n=x-3.mp4") {
		t.Errorf("parent has no video; it must not offer one: %s", out)
	}
}

func TestRenderCardImages(t *testing.T) {
	it := core.Item{
		App: "x", ID: "60", Title: "two shots", Body: "two shots",
		Source: "@alice", URL: "https://x.com/alice/status/60",
		Images: []string{"https://pbs.twimg.com/media/one.jpg", "https://pbs.twimg.com/media/two.jpg"},
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `<button class="img"`) {
		t.Fatalf("expected an image toggle in the footer: %s", out)
	}
	// Collapsed by default, and unopened images cost no bandwidth: the URL sits
	// in data-src until the toggle promotes it.
	if !strings.Contains(out, `<div class="imgbox hid">`) {
		t.Errorf("images should start collapsed: %s", out)
	}
	if strings.Contains(out, `<img src=`) {
		t.Errorf("images must not load before the toggle: %s", out)
	}
	for _, u := range it.Images {
		if !strings.Contains(out, `data-src="`+u+`"`) {
			t.Errorf("missing image %s: %s", u, out)
		}
	}

	// A quoted post's images get the same treatment, and one toggle covers both.
	it.Images = nil
	it.Quote = &core.Quote{Source: "@eve", Text: "look", Images: []string{"https://pbs.twimg.com/media/q.jpg"}}
	out = renderCard(t, it)
	if !strings.Contains(out, `<button class="img"`) {
		t.Errorf("a quote-only image should still offer the toggle: %s", out)
	}
	if !strings.Contains(out, `data-src="https://pbs.twimg.com/media/q.jpg"`) {
		t.Errorf("expected the quoted post's image: %s", out)
	}

	// No images anywhere -> no toggle, no image block.
	it.Quote = nil
	out = renderCard(t, it)
	if strings.Contains(out, `class="img"`) || strings.Contains(out, "imgbox") {
		t.Errorf("image toggle should be absent without images: %s", out)
	}
}

func TestSavedQuoteRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	s := loadSaved(path)
	it := core.Item{
		App: "x", ID: "3", Title: "see this", Body: "see this", Source: "@dave",
		Quote: &core.Quote{Source: "@eve", Author: "Eve", Text: "quoted body", URL: "https://x.com/eve/status/30"},
	}
	if err := s.add(it, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := loadSaved(path).list(time.Now())[0]
	if got.Quote == nil || got.Quote.Source != "@eve" || got.Quote.Text != "quoted body" {
		t.Fatalf("quote lost in the saved round trip: %+v", got.Quote)
	}
}

func TestDownloadGuards(t *testing.T) {
	for _, bad := range []string{
		"", "http://video.twimg.com/a.mp4", "https://evil.com/a.mp4",
		"https://video.twimg.com.evil.com/a.mp4", "://nope",
	} {
		if _, err := parseVideoURL(bad); err == nil {
			t.Errorf("parseVideoURL(%q) should be rejected", bad)
		}
	}
	if _, err := parseVideoURL("https://video.twimg.com/amplify_video/1/vid/avc1/720x1280/x.mp4?tag=14"); err != nil {
		t.Errorf("real CDN URL rejected: %v", err)
	}
	if got := dlName("x-123.mp4"); got != "x-123.mp4" {
		t.Errorf("dlName = %q", got)
	}
	if got := dlName(`../../etc/passwd"`); got != "....etcpasswd" {
		t.Errorf("dlName should strip separators and quotes, got %q", got)
	}
	if got := dlName(""); got != "video.mp4" {
		t.Errorf("empty name should default, got %q", got)
	}
}

func TestSavedStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	s := loadSaved(path)
	if s.count() != 0 {
		t.Fatalf("fresh store should be empty, got %d", s.count())
	}

	it := core.Item{
		App: "x", ID: "1", Title: "a post", Body: "body text",
		Source: "@alice", URL: "https://x.com/alice/status/1",
		At:    time.Now().Add(-72 * time.Hour),
		Video: "https://video.twimg.com/a.mp4",
	}
	if err := s.add(it, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.add(it, time.Now()); err != nil { // saving twice must not duplicate
		t.Fatal(err)
	}
	if s.count() != 1 || !s.has("x", "1") {
		t.Fatalf("expected exactly one saved item, got %d", s.count())
	}

	// A second process (or a restart) sees the same list from disk.
	reloaded := loadSaved(path)
	if reloaded.count() != 1 || !reloaded.has("x", "1") {
		t.Fatalf("store did not persist: %d items", reloaded.count())
	}
	got := reloaded.list(time.Now())[0]
	if got.Title != "a post" || got.Video != "https://video.twimg.com/a.mp4" {
		t.Errorf("item lost fields in the round trip: %+v", got)
	}
	// Age is recomputed from the publish time, not frozen at save time.
	if got.Age != "3d ago" {
		t.Errorf("age = %q, want it recomputed to 3d ago", got.Age)
	}

	if err := reloaded.remove("x", "1"); err != nil {
		t.Fatal(err)
	}
	if reloaded.count() != 0 || loadSaved(path).count() != 0 {
		t.Fatal("unsave should persist too")
	}
}

// The saved list is ordered by when you saved things, newest first — the
// publish dates are all over the place and are not what you came back for.
func TestSavedListOrderedBySaveTime(t *testing.T) {
	s := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	base := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	// Saved oldest-first, but published newest-first: the two orders disagree.
	for i, id := range []string{"first", "second", "third"} {
		it := core.Item{App: "x", ID: id, Title: id, At: base.Add(time.Duration(-i) * time.Hour)}
		if err := s.add(it, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, it := range s.list(base.Add(time.Hour)) {
		got = append(got, it.ID)
	}
	want := []string{"third", "second", "first"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("saved order = %v, want most recently saved first %v", got, want)
	}
	// Re-saving an item moves it back to the top.
	if err := s.add(core.Item{App: "x", ID: "first", Title: "first"}, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if top := s.list(base.Add(2 * time.Hour))[0].ID; top != "first" {
		t.Errorf("re-saved item should lead the list, got %q", top)
	}
}

func TestSavedPageAndButton(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	empty := renderSavedPage(t, store)
	if !strings.Contains(empty, "Nothing saved yet") {
		t.Fatalf("expected an empty-state note: %s", empty)
	}
	// The saved view never offers to mark things read.
	if strings.Contains(empty, "mark all read") {
		t.Fatal("mark-all-read must not appear in the saved view")
	}
	if !strings.Contains(empty, `data-savedview="true"`) {
		t.Fatal("saved view should flag itself so scroll-to-read stays off")
	}

	if err := store.add(core.Item{App: "reddit", ID: "7", Title: "kept", Body: "compact-hidden-body", Source: "r/go", URL: "https://reddit.test/7", Video: "https://video.test/7.mp4"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	page := renderSavedPage(t, store)
	if !strings.Contains(page, "kept") {
		t.Fatalf("saved item missing from the saved view: %s", page)
	}
	// Cards in the saved view render as already saved.
	if !strings.Contains(page, `data-saved="1"`) || !strings.Contains(page, ">saved</button>") {
		t.Fatalf("expected an unsave-able button: %s", page)
	}
	if !strings.Contains(page, `id="savedmode"`) || !strings.Contains(page, `>full</a>`) || !strings.Contains(page, `compact=1`) {
		t.Fatalf("the full saved view should offer its compact counterpart: %s", page)
	}
	for _, persistence := range []string{
		`localStorage.setItem('tui:saved-compact', compact)`,
		`localStorage.getItem('tui:saved-compact') === '1'`,
		`u.searchParams.set('compact', '1')`,
	} {
		if !strings.Contains(page, persistence) {
			t.Fatalf("saved layout should persist through %q: %s", persistence, page)
		}
	}

	items := store.list(time.Now())
	compact := renderInput(t, pageInput{
		items: items, total: len(items), now: time.Now(), saved: store,
		savedView: true, savedCompact: true,
		query: url.Values{"saved": {"1"}, "compact": {"1"}},
	})
	if !strings.Contains(compact, `id="savedmode"`) || !strings.Contains(compact, `>compact</a>`) {
		t.Fatalf("the compact saved view should say which mode it is in: %s", compact)
	}
	for _, content := range []string{"compact-hidden-body", `<video`} {
		if !strings.Contains(compact, content) {
			t.Fatalf("compact saved rows should retain hidden detail %q: %s", content, compact)
		}
	}
	for _, action := range []string{`class="open"`, `class="save"`, `data-saved="1"`, `>saved</button>`, `class="share"`, `class="detail"`, `>details</button>`} {
		if !strings.Contains(compact, action) {
			t.Fatalf("compact saved rows should retain footer action %q: %s", action, compact)
		}
	}
	if !strings.Contains(compact, "kept") {
		t.Fatalf("compact saved row lost its title: %s", compact)
	}
	if got := savedModeHref(url.Values{"saved": {"1"}, "compact": {"1"}, "app": {"reddit"}}, true); got != "/?app=reddit&compact=0&saved=1" {
		t.Fatalf("full-mode href = %q, want saved filter preserved", got)
	}
	if got := buildSavedCompactCard(core.Item{App: "x", ID: "8", Title: "post text", Body: "post text"}, listClips).ListTitle; got != "post text" {
		t.Fatalf("compact untitled post = %q, want its text as the title", got)
	}
	xCompact := renderInput(t, pageInput{
		items: []core.Item{{App: "x", ID: "8", Title: "post text", Body: "post text"}},
		total: 1, now: time.Now(), saved: store, savedView: true, savedCompact: true,
		query: url.Values{"saved": {"1"}, "compact": {"1"}},
	})
	if !strings.Contains(xCompact, `class="card compact expandable" data-app="x"`) {
		t.Fatalf("compact x post needs its compact text treatment: %s", xCompact)
	}

	// The feed view links to the saved list and shows its count.
	feed := renderPage(t, nil, []string{"x"}, nil, "following", "")
	if !strings.Contains(feed, `href="/?saved=1"`) {
		t.Fatalf("expected a saved link in the header: %s", feed)
	}
	// Names, not numbers: the row has to fit four of them on a phone.
	if strings.Contains(feed, `<span id="unreadn">`) {
		t.Fatal("the header counts belong on the chips, which have room for them")
	}
}

func TestSavedTagControlsAndFilters(t *testing.T) {
	items := []core.Item{
		{App: "reddit", ID: "1", Title: "tagged twice"},
		{App: "x", ID: "2", Title: "fun"},
		{App: "reddit", ID: "3", Title: "nothing yet"},
	}
	tags := map[string][]string{
		items[0].Key(): {"later", "useful"},
		items[1].Key(): {"fun"},
	}
	q := url.Values{"saved": {"1"}, "compact": {"1"}, "app": {"reddit"}, "tag": {"later"}}
	chips := savedTagFilters(items, tags, "later", q)
	page := renderInput(t, pageInput{
		items: items, total: len(items), now: time.Now(), savedView: true, savedCompact: true,
		query: q, tags: tags, tagFilters: chips,
	})
	for _, want := range []string{
		`id="tagfilters"`,
		`<span class="filtersep">|</span>`,
		`data-key="untagged"`,
		`data-key="later" data-on="1"`,
		`class="fchip hid"`,
		`var TAG_OPTIONS = ["later","useful","list","fun","nsfw"]`,
		`if(SAVED_VIEW) document.querySelectorAll('article.card')`,
		`footer.insertAdjacentElement('afterend', row)`,
		`fetch('/tags', {method:'POST', body:fd})`,
		`chip.classList.toggle('hid', next === 0 && chip.dataset.on !== '1')`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("saved tag UI missing %q: %s", want, page)
		}
	}
	if strings.Contains(page, `<div class="filters tagfilters"`) {
		t.Fatal("tag filters should share the source/type row")
	}
	counts := map[string]int{}
	for _, chip := range chips {
		counts[chip.Key] = chip.Count
	}
	if counts["later"] != 1 || counts["useful"] != 1 || counts["fun"] != 1 || counts["untagged"] != 1 || counts["list"] != 0 {
		t.Fatalf("tag counts = %v", counts)
	}
	if got := filterSavedByTag(items, tags, "later"); len(got) != 1 || got[0].ID != "1" {
		t.Fatalf("later filter = %+v", got)
	}
	if got := filterSavedByTag(items, tags, "untagged"); len(got) != 1 || got[0].ID != "3" {
		t.Fatalf("untagged filter = %+v", got)
	}
	if got := tagHref(q, "later", true); got != "/?app=reddit&compact=1&saved=1" {
		t.Fatalf("cleared tag href = %q", got)
	}
	if got := tagHref(q, "fun", false); got != "/?app=reddit&compact=1&saved=1&tag=fun" {
		t.Fatalf("changed tag href = %q", got)
	}
	if got := chipHref(q, feedSel{Kind: "app", Key: "x"}); got != "/?app=x&compact=1&saved=1&tag=later" {
		t.Fatalf("source href dropped tag filter: %q", got)
	}
	if got := savedModeHref(q, true); got != "/?app=reddit&compact=0&saved=1&tag=later" {
		t.Fatalf("layout href dropped tag filter: %q", got)
	}
}

func TestCardType(t *testing.T) {
	cases := []struct {
		name string
		it   core.Item
		want string
	}{
		{"plain post", core.Item{App: "reddit", Title: "hi", Body: "there"}, "text"},
		{"attached video", core.Item{App: "x", Video: "https://video.twimg.com/a.mp4"}, "video"},
		{"quoted video", core.Item{App: "x", Quote: &core.Quote{Video: "https://video.twimg.com/a.mp4"}}, "video"},
		{"redgifs link", core.Item{App: "reddit", URL: "https://www.redgifs.com/watch/elementaryhoarseflea"}, "video"},
		// The player is built in the browser from the link, but the item is a
		// video all the same.
		{"youtube link", core.Item{App: "folo", Body: "clip: https://youtu.be/aqz-KE-bpKQ"}, "video"},
		{"podcast", core.Item{App: "inoreader", Audio: "https://ex.com/ep.mp3"}, "audio"},
		{"both", core.Item{App: "x", Video: "https://video.twimg.com/a.mp4", Audio: "https://ex.com/ep.mp3"}, "audio"},
		{"long video over an episode", core.Item{
			App: "x", Video: "https://video.twimg.com/a.mp4", VidSecs: 3600, Audio: "https://ex.com/ep.mp3",
		}, "audio"},
		// A clip the source says runs under videoFloor is a short rather than a
		// video: a timeline is full of twenty-second loops attached to a sentence,
		// and counting those as video makes the chip promise a screenful of
		// watching and deliver scrolling. It still plays on its card.
		{"fifteen-second clip", core.Item{App: "xforyou", Video: "https://video.twimg.com/a.mp4", VidSecs: 15}, "short"},
		{"short quoted clip", core.Item{App: "x", Quote: &core.Quote{Video: "https://video.twimg.com/a.mp4", VidSecs: 30}}, "short"},
		// An episode with a promo clip attached is still an episode: the clip is
		// not what you would sit down for.
		{"short clip over an episode", core.Item{
			App: "x", Video: "https://video.twimg.com/a.mp4", VidSecs: 20, Audio: "https://ex.com/ep.mp3",
		}, "audio"},
		// Five minutes exactly is not under the floor, so it is a video.
		{"at the floor", core.Item{App: "bilibili", Video: "https://ex.com/v.mp4", VidSecs: videoFloor}, "video"},
		{"just over the floor", core.Item{App: "bilibili", Video: "https://ex.com/v.mp4", VidSecs: videoFloor + 1}, "video"},
		// The longest clip on the card decides: a talk with a reaction gif quoted
		// under it is still a talk.
		{"long over short", core.Item{
			App: "x", Video: "https://video.twimg.com/a.mp4", VidSecs: 900,
			Quote: &core.Quote{Video: "https://video.twimg.com/b.mp4", VidSecs: 5},
		}, "video"},
		{"short over long", core.Item{
			App: "x", Video: "https://video.twimg.com/a.mp4", VidSecs: 5,
			Quote: &core.Quote{Video: "https://video.twimg.com/b.mp4", VidSecs: 900},
		}, "video"},
		// Nobody said how long this one runs, and not knowing is not knowing it is
		// short: a YouTube link's length is looked up from the browser, and a
		// redgifs clip is not resolved until you ask for it.
		{"length unreported", core.Item{App: "reddit", Video: "https://ex.com/v.mp4"}, "video"},
		// Except an x GIF, which x never gives a length but is always a loop.
		{"x gif", core.Item{App: "xforyou", Video: "https://video.twimg.com/tweet_video/HT0pwgCW0AAiNws.mp4"}, "short"},
		{"quoted x gif", core.Item{App: "x", Quote: &core.Quote{Video: "https://video.twimg.com/tweet_video/a.mp4"}}, "short"},
		{"long video over a quoted gif", core.Item{
			App: "x", Video: "https://video.twimg.com/ext_tw_video/1/a.mp4", VidSecs: 900,
			Quote: &core.Quote{Video: "https://video.twimg.com/tweet_video/b.mp4"},
		}, "video"},
		// Once a length is known — an app that stated one, or a lookup that filled
		// it in after the fetch — a linked YouTube clip is judged like any other.
		{"short youtube link", core.Item{App: "reddit", URL: "https://youtu.be/aqz-KE-bpKQ", VidSecs: 42}, "short"},
	}
	for _, c := range cases {
		if got := buildCard(c.it, false, listClips).Type; got != c.want {
			t.Errorf("%s: type = %q, want %q", c.name, got, c.want)
		}
		if out := renderCard(t, c.it); !strings.Contains(out, `data-type="`+c.want+`"`) {
			t.Errorf("%s: card should carry its type: %s", c.name, out)
		}
	}
}

// A link post carries its video in the one field the card never draws: the
// open link goes to the discussion, the body is the poster's own words, and the
// page has nothing to grow a player from unless the card names the video.
func TestCardNamesTheVideoItLinks(t *testing.T) {
	it := core.Item{
		App: "reddit", ID: "1wkewor", Title: "a record shop tour",
		URL: "https://youtu.be/aqz-KE-bpKQ", Body: "I filmed a visit to Asakusa.",
	}
	if got := buildCard(it, false, listClips).YouTube; got != "aqz-KE-bpKQ" {
		t.Errorf("card's youtube id = %q, want the linked video", got)
	}
	out := renderCard(t, it)
	if !strings.Contains(out, `data-yt="aqz-KE-bpKQ"`) {
		t.Errorf("card should name the video it links: %s", out)
	}
	// The open link still goes to the discussion, which is why the id is needed.
	if !strings.Contains(out, "old.reddit.com/comments/1wkewor/") {
		t.Errorf("card should still open the post itself: %s", out)
	}
	if got := buildCard(core.Item{App: "reddit", Title: "no video here"}, false, listClips).YouTube; got != "" {
		t.Errorf("a post about nothing named %q", got)
	}
}

func TestCardFilters(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	now := time.Now()
	items := []core.Item{
		{App: "reddit", ID: "1", Title: "read me", Source: "r/go"},
		{App: "reddit", ID: "2", Title: "clip", URL: "https://www.redgifs.com/watch/elementaryhoarseflea"},
		{App: "x", ID: "3", Title: "post", Source: "@vera"},
		{App: "x", ID: "5", Title: "loop", Source: "@vera", Video: "https://video.twimg.com/loop.mp4", VidSecs: 15},
		{App: "inoreader", ID: "4", Title: "episode", Audio: "https://ex.com/ep.mp3"},
	}
	for _, it := range items {
		if err := store.add(it, now); err != nil {
			t.Fatal(err)
		}
	}
	page := renderSavedPage(t, store)
	for _, want := range []string{
		`<div class="filters" id="filters">`,
		`data-kind="app" data-key="reddit" data-on="0"`,
		`data-kind="app" data-key="x"`,
		`data-kind="app" data-key="inoreader"`,
		`data-kind="type" data-key="text"`,
		`data-kind="type" data-key="video"`,
		`data-kind="type" data-key="short"`,
		`data-kind="type" data-key="audio"`,
		// A pick is a page load, and on the saved list it stays on the saved list.
		`href="/?app=reddit&amp;saved=1"`,
		`href="/?saved=1&amp;type=video"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("saved page missing %s:\n%s", want, page)
		}
	}
	// The busiest source leads, and every chip states what it would leave.
	if i, j := strings.Index(page, `data-key="reddit"`), strings.Index(page, `data-key="x"`); i > j {
		t.Error("reddit has two saved items, so its chip should come first")
	}
	if !strings.Contains(page, `<span class="fn">2</span>`) {
		t.Errorf("expected a count on the reddit chip: %s", page)
	}

	// The feed is served from the backlog cache, so it arrives whole too and
	// gets the same cloud: same groups, same counts, same markup.
	feed := renderPage(t, items, []string{"reddit", "x"}, nil, "following", "")
	for _, want := range []string{
		`<div class="filters" id="filters">`,
		`data-kind="app" data-key="reddit" data-on="0"`,
		`data-kind="type" data-key="video"`,
		`data-kind="type" data-key="short"`,
		`data-kind="type" data-key="audio"`,
		`href="/?app=reddit"`,
		`href="/?type=video"`,
		`href="/?type=short"`,
	} {
		if !strings.Contains(feed, want) {
			t.Errorf("feed page missing %s:\n%s", want, feed)
		}
	}
	// Nothing is picked, so the whole feed's own chip is the one that is on.
	if !strings.Contains(feed, `href="/" data-kind="all" data-key="all" data-on="1"`) {
		t.Errorf("the all chip should be on when nothing narrows the feed: %s", feed)
	}
}

// A pick is served, not hidden: the page carries that chip's items alone, and
// the chip counts still come from the whole list so each one says what picking
// it would bring.
func TestPickIsServedNotHidden(t *testing.T) {
	items := []core.Item{
		{App: "reddit", ID: "1", Title: "read me"},
		{App: "reddit", ID: "2", Title: "clip", Video: "https://video.twimg.com/a.mp4"},
		{App: "x", ID: "3", Title: "post"},
	}
	all := tallyItems(items)
	picked := selectItems(items, feedSel{Kind: "app", Key: "reddit"})
	if len(picked) != 2 || picked[0].ID != "1" || picked[1].ID != "2" {
		t.Fatalf("an app pick should leave that app's items: %+v", picked)
	}
	if v := selectItems(items, feedSel{Kind: "type", Key: "video"}); len(v) != 1 || v[0].ID != "2" {
		t.Fatalf("a type pick should leave that kind: %+v", v)
	}
	// For You is fetched, not sliced out of anything here.
	if f := selectItems(items, feedSel{Kind: "x", Key: "foryou"}); len(f) != 0 {
		t.Fatalf("the For You pick takes no cached items: %+v", f)
	}

	p := renderInput(t, pageInput{
		items: picked, total: len(picked), apps: []string{"reddit", "x"}, now: time.Now(),
		sel: feedSel{Kind: "app", Key: "reddit"}, tally: &all, query: url.Values{"app": {"reddit"}},
	})
	if !strings.Contains(p, `data-kind="app" data-key="reddit" data-on="1"`) {
		t.Errorf("the picked chip should render as on: %s", p)
	}
	// x still counts its one item, though this page shows none of it.
	if !strings.Contains(p, `class="fn ok">1<`) {
		t.Errorf("the chips count the whole list, not this page: %s", p)
	}
	// The header counts every source, or it would just repeat the picked chip
	// and nothing on the page would state the whole.
	if !strings.Contains(p, `<span>all</span><span class="fn">3</span>`) {
		t.Errorf("the whole feed's chip should count all three, not the two picked: %s", p)
	}
	// The chip that is on links back to everything, as does the all chip, which
	// is the way back now that "clear" is gone.
	if !strings.Contains(p, `href="/" data-kind="app" data-key="reddit" data-on="1"`) {
		t.Errorf("tapping the picked chip should put the whole list back: %s", p)
	}
	if !strings.Contains(p, `href="/" data-kind="all" data-key="all" data-on="0"`) {
		t.Errorf("the all chip should be off and lead back to everything: %s", p)
	}
	// One at a time: picking another app replaces this pick rather than adding to it.
	if !strings.Contains(p, `href="/?app=x" data-kind="app" data-key="x"`) {
		t.Errorf("another chip should replace the pick, not stack with it: %s", p)
	}
	// Nothing left after a pick says so, rather than claiming inbox zero.
	empty := renderInput(t, pageInput{
		items: nil, total: 0, apps: []string{"reddit", "x"}, now: time.Now(),
		sel: feedSel{Kind: "app", Key: "reddit"}, tally: &all, query: url.Values{"app": {"reddit"}},
	})
	if !strings.Contains(empty, "Nothing unread from that chip.") {
		t.Errorf("an emptied pick is not inbox zero: %s", empty)
	}
}

// One chip at a time, so the request names one and the links swap it rather
// than piling params up. ?x=foryou is the spelling For You had while it was a
// live fetch, and it still lands on that source.
func TestChipQueryIsOnePick(t *testing.T) {
	sels := []struct {
		q    string
		want feedSel
	}{
		{"", feedSel{}},
		{"app=reddit", feedSel{Kind: "app", Key: "reddit"}},
		{"type=video", feedSel{Kind: "type", Key: "video"}},
		{"type=short", feedSel{Kind: "type", Key: "short"}},
		{"type=nonsense", feedSel{}},
		{"app=xforyou", feedSel{Kind: "app", Key: xForYouApp}},
		{"x=foryou", feedSel{Kind: "app", Key: xForYouApp}},
		{"x=following", feedSel{}},
		{"x=foryou&app=reddit&type=video", feedSel{Kind: "app", Key: xForYouApp}},
		{"app=reddit&type=video", feedSel{Kind: "app", Key: "reddit"}},
	}
	for _, c := range sels {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := parseSel(q); got != c.want {
			t.Errorf("parseSel(%q) = %+v, want %+v", c.q, got, c.want)
		}
	}

	hrefs := []struct {
		q    string
		sel  feedSel
		want string
	}{
		{"app=reddit", feedSel{Kind: "app", Key: "x"}, "/?app=x"},
		{"type=video", feedSel{Kind: "app", Key: "x"}, "/?app=x"},
		{"app=reddit", feedSel{}, "/"},
		// The old spelling is dropped rather than carried forward.
		{"x=foryou", feedSel{}, "/"},
		{"x=foryou", feedSel{Kind: "app", Key: xForYouApp}, "/?app=xforyou"},
		// The sort order and the saved view are not picks, so they ride along.
		{"order=desc&app=x", feedSel{Kind: "type", Key: "audio"}, "/?order=desc&type=audio"},
		{"saved=1", feedSel{Kind: "app", Key: "x"}, "/?app=x&saved=1"},
	}
	for _, c := range hrefs {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := chipHref(q, c.sel); got != c.want {
			t.Errorf("chipHref(%q, %+v) = %q, want %q", c.q, c.sel, got, c.want)
		}
	}
}

// The header's far end says which way the feed runs and turns it around, over
// the whole backlog rather than the window of it this page carries — so it is a
// link the server answers, and the order it lands on is always spelled out. One
// link, three orders: oldest, newest, then the sift's own best-first.
func TestOrderToggle(t *testing.T) {
	hrefs := []struct {
		q     string
		order string
		want  string
	}{
		{"", orderAsc, "/?order=desc"},
		{"", orderDesc, "/?order=best"},
		{"", orderBest, "/?order=asc"},
		{"order=asc", orderAsc, "/?order=desc"},
		{"order=desc", orderDesc, "/?order=best"},
		// A pick rides along: turning the feed around should not clear the chip.
		{"order=desc&app=reddit", orderDesc, "/?app=reddit&order=best"},
		{"x=foryou", orderAsc, "/?order=desc&x=foryou"},
	}
	for _, c := range hrefs {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := orderHref(q, c.order); got != c.want {
			t.Errorf("orderHref(%q, %s) = %q, want %q", c.q, c.order, got, c.want)
		}
	}

	feed := func(order string) string {
		return renderInput(t, pageInput{
			items: []core.Item{{App: "x", ID: "1", Title: "a"}}, total: 1,
			apps: []string{"x"}, now: time.Now(), order: order, query: url.Values{},
		})
	}
	// The word is the order the page is already in, not the one a tap would bring.
	if p := feed(orderAsc); !strings.Contains(p, `href="/?order=desc"`) || !strings.Contains(p, `>oldest</a>`) {
		t.Errorf("oldest-first should say so and offer newest: %s", p)
	}
	if p := feed(orderDesc); !strings.Contains(p, `href="/?order=best"`) || !strings.Contains(p, `>newest</a>`) {
		t.Errorf("newest-first should say so and offer best: %s", p)
	}
	if p := feed(orderBest); !strings.Contains(p, `href="/?order=asc"`) || !strings.Contains(p, `>best</a>`) {
		t.Errorf("best-first should say so and offer oldest: %s", p)
	}
	// The saved and blocked lists are ordered by when you saved or blocked
	// something, which the toggle has no say over, so it isn't drawn there.
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	if p := renderSavedPage(t, store); strings.Contains(p, `id="sortlink"`) {
		t.Errorf("the saved list has an order of its own: %s", p)
	}
	// Nor with nothing logged in, where there is no feed to turn around.
	if p := renderPage(t, nil, nil, nil, "following", ""); strings.Contains(p, `id="sortlink"`) {
		t.Errorf("no apps, no feed, no toggle: %s", p)
	}
}

// Which layout you get is the browser's to ask for, and there is no flag on the
// server to argue with: the deck is asked for, and anything else is the list.
func TestTailnetReachable(t *testing.T) {
	for _, host := range []string{"", "0.0.0.0", "::", "100.121.244.89"} {
		if !tailnetReachable(host, "100.121.244.89") {
			t.Errorf("host %q should advertise the tailnet URL", host)
		}
	}
	for _, host := range []string{"127.0.0.1", "localhost", "192.168.1.10"} {
		if tailnetReachable(host, "100.121.244.89") {
			t.Errorf("host %q should not advertise an unreachable tailnet URL", host)
		}
	}
}

func TestDeckWanted(t *testing.T) {
	cases := []struct {
		q    string
		want bool
	}{
		{"", false},
		{"deck=1", true},
		{"deck=0", false},
		{"deck=yes", false},
		{"deck=", false},
	}
	for _, c := range cases {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := deckWanted(q); got != c.want {
			t.Errorf("deckWanted(%q) = %t, want %t", c.q, got, c.want)
		}
	}
}

func TestClientWindowDependsOnLayout(t *testing.T) {
	if got := clientWindow(false); got != 100 {
		t.Fatalf("list window = %d, want 100", got)
	}
	if got := clientWindow(true); got != 100 {
		t.Fatalf("deck window = %d, want 20", got)
	}
}

func TestDeckLoadsNextWindowAfterFlushing(t *testing.T) {
	in := pageInput{
		items: []core.Item{{App: "x", ID: "1", Title: "a"}}, total: 2,
		apps: []string{"x"}, now: time.Now(), swipe: true,
	}
	p := renderInput(t, in)
	if !strings.Contains(p, `at >= cards.length && MORE`) {
		t.Fatal("a partial deck should detect when its window is exhausted")
	}
	if !strings.Contains(p, `flushPending().then(function(){ location.reload(); });`) {
		t.Fatal("the next deck should load only after pending reads flush")
	}
}

func TestDeckToggle(t *testing.T) {
	hrefs := []struct {
		q    string
		deck bool
		want string
	}{
		{"", true, "/?deck=0"},
		{"", false, "/?deck=1"},
		{"deck=1", true, "/?deck=0"},
		{"deck=0", false, "/?deck=1"},
		// The pick and the order ride along: changing the shape of the page should
		// not change which cards are on it or which way they run.
		{"deck=1&app=reddit&order=desc", true, "/?app=reddit&deck=0&order=desc"},
	}
	for _, c := range hrefs {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := deckHref(q, c.deck); got != c.want {
			t.Errorf("deckHref(%q, deck=%t) = %q, want %q", c.q, c.deck, got, c.want)
		}
	}

	page := func(deck bool) string {
		return renderInput(t, pageInput{
			items: []core.Item{{App: "x", ID: "1", Title: "a"}}, total: 1,
			apps: []string{"x"}, now: time.Now(), swipe: deck, query: url.Values{},
		})
	}
	// The word is the layout the page is already in, not the one a tap would bring.
	if p := page(false); !strings.Contains(p, `href="/?deck=1"`) || !strings.Contains(p, `>list</a>`) {
		t.Errorf("the list should say so and offer the deck: %s", p)
	}
	if p := page(true); !strings.Contains(p, `href="/?deck=0"`) || !strings.Contains(p, `>deck</a>`) {
		t.Errorf("the deck should say so and offer the list: %s", p)
	}
	// The saved and blocked lists are never dealt as a deck, so there is nothing
	// to toggle on them — nor with nothing logged in.
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	if p := renderSavedPage(t, store); strings.Contains(p, `id="decklink"`) {
		t.Errorf("the saved list has no layout to switch: %s", p)
	}
	if p := renderPage(t, nil, nil, nil, "following", ""); strings.Contains(p, `id="decklink"`) {
		t.Errorf("no apps, no cards, no toggle: %s", p)
	}
}

// A browser with nothing remembered guesses once from the device: a thumb gets
// the deck, anything else the list the server already sends.
func TestFirstVisitFollowsThePointer(t *testing.T) {
	page := renderInput(t, pageInput{
		items: []core.Item{{App: "x", ID: "1", Title: "a"}}, total: 1,
		apps: []string{"x"}, now: time.Now(), query: url.Values{},
	})
	if !strings.Contains(page, `if (kept !== '1' && kept !== '0' && matchMedia('(pointer: coarse)').matches) kept = '1';`) {
		t.Errorf("a first visit should read the pointer: %s", page)
	}
	// Only the deck is ever worth asking for, the list being what a request that
	// says nothing already gets.
	if !strings.Contains(page, `if (kept === '1'){ u.searchParams.set('deck', '1'); moved = true; }`) {
		t.Errorf("the list costs no redirect: %s", page)
	}
	// The order and the layout are settled together rather than one redirect each.
	if strings.Count(page, "location.replace") != 1 {
		t.Errorf("the head should redirect at most once: %s", page)
	}
}

// Reading is scrolling past a card, so a page that arrives already scrolled -- a
// Firefox reload restoring the offset, a back button -- must not count the whole
// list above it as read.
func TestScrollMarkIgnoresRestoredScroll(t *testing.T) {
	feed := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x"}, nil, "following", "")
	if !strings.Contains(feed, "history.scrollRestoration = 'manual'") {
		t.Error("where the feed starts is ours to set, not the browser's to restore")
	}
	if !strings.Contains(feed, "if(el.dataset.behind) return;") {
		t.Error("a card that was never on screen cannot have been scrolled past")
	}
	if !strings.Contains(feed, "if(en.isIntersecting){ delete el.dataset.behind; return; }") {
		t.Error("a card that comes into view is readable again from there on")
	}
	if !strings.Contains(feed, "navigator.sendBeacon('/mark', fd)") {
		t.Error("a refresh inside the queue's window must not lose the reads")
	}
}

// The deck gets the same chips as the feed, and nothing client-side is left to
// hide cards with: the page it was served is already the pick.
func TestDeckChipsAreLinksToo(t *testing.T) {
	page := renderSwipePage(t,
		[]core.Item{
			{App: "x", ID: "1", Title: "post"},
			{App: "reddit", ID: "2", Title: "clip", Video: "https://video.twimg.com/a.mp4"},
		}, "x", "reddit")
	if !strings.Contains(page, `id="filters"`) {
		t.Fatalf("the deck gets the same chips as the feed:\n%s", page)
	}
	if strings.Contains(page, "fout") {
		t.Error("nothing filters cards in the browser any more")
	}
	if strings.Contains(page, "onFilterChange") {
		t.Error("the deck deals from the page it was served")
	}
	// Every card on the page is a card in the deck, so the end of it is the end.
	if !strings.Contains(page, "endEl.classList.toggle('hid', !done)") {
		t.Error("the end note should follow the end of the deck")
	}
}

func TestMarkAllClearsTheServerSelection(t *testing.T) {
	page := renderPage(t, []core.Item{{App: "x", ID: "1", Title: "a"}}, []string{"x"}, nil, "following", "")
	if !strings.Contains(page, `if((SWIPE || SUMMARY_ON) && !window.confirm(asks)) return;`) {
		t.Error("deck mark-all should ask before changing any card")
	}
	// Under a briefing it clears what that briefing read, which is not the pick
	// behind it once the whole feed's cap has bitten.
	if !strings.Contains(page, `fd.append('brief', BRIEF.key); if(BRIEF.gen) fd.append('gen', BRIEF.gen);`) {
		t.Error("mark-all under a briefing should name the briefing and the run that wrote it")
	}
	if !strings.Contains(page, `if (open) BRIEF = {key: mine, count: n, gen: stampedAt};`) {
		t.Error("the briefing on screen should carry the stamp of the run it came from")
	}
	if !strings.Contains(page, `fetch('/mark-all', {method:'POST', body:fd})`) {
		t.Error("mark-all should ask the server to clear the full selection")
	}
	if !strings.Contains(page, `['app', 'type', 'x', 'sub', 'skipped', 'pinned', 'gist', 'mine', 'rank'].forEach`) {
		t.Error("mark-all should carry the active filter to the server")
	}
	if strings.Contains(page, `var groups = {};`) || strings.Contains(page, `groups[app]`) {
		t.Error("mark-all must not group rendered card ids in the browser")
	}
}

// A group whose chips would all stay lit filters nothing, so it isn't drawn —
// and a saved list of one kind from one app gets no cloud at all.
func TestCardFiltersSkipPointlessGroups(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	now := time.Now()
	for _, it := range []core.Item{
		{App: "reddit", ID: "1", Title: "one", Source: "r/go"},
		{App: "reddit", ID: "2", Title: "two", Source: "r/go"},
	} {
		if err := store.add(it, now); err != nil {
			t.Fatal(err)
		}
	}
	if page := renderSavedPage(t, store); strings.Contains(page, `data-kind="`) {
		t.Errorf("one source, one type: nothing to filter by:\n%s", page)
	}

	if err := store.add(core.Item{App: "reddit", ID: "3", Title: "clip", Video: "https://video.twimg.com/a.mp4"}, now); err != nil {
		t.Fatal(err)
	}
	page := renderSavedPage(t, store)
	if !strings.Contains(page, `data-kind="type"`) {
		t.Errorf("a mixed-type list should offer the type group: %s", page)
	}
	if strings.Contains(page, `data-kind="app"`) {
		t.Errorf("everything is from reddit, so the source group is noise: %s", page)
	}
}

// Where you left off is kept with the saved item, so it survives the page, a
// restart, and the trip to another device through the synced store.
func TestSavedPlaybackPosition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saved.json")
	store := loadSaved(path)
	ep := core.Item{App: "inoreader", ID: "9", Title: "episode", Audio: "https://ex.com/ep.mp3"}
	if err := store.add(ep, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Nothing to resume until something reports a position.
	if page := renderSavedPage(t, store); strings.Contains(page, "data-pos=") {
		t.Errorf("a fresh save has no position: %s", page)
	}

	kept, err := store.setPos("inoreader", "9", "https://ex.com/ep.mp3", 615.5)
	if err != nil || !kept {
		t.Fatalf("setPos = %v, %v; want it kept", kept, err)
	}
	page := renderSavedPage(t, store)
	if !strings.Contains(page, `data-pos="615.5" data-pos-key="https://ex.com/ep.mp3"`) {
		t.Errorf("card should carry the resume point: %s", page)
	}

	// It is on disk, not just in this process.
	reloaded := loadSaved(path)
	if at, src := reloaded.pos("inoreader", "9"); at != 615.5 || src != "https://ex.com/ep.mp3" {
		t.Errorf("after reload: %v %q, want the stored position", at, src)
	}

	// Re-saving refreshes the item, not where you got to in it.
	if err := reloaded.add(ep, time.Now()); err != nil {
		t.Fatal(err)
	}
	if at, _ := reloaded.pos("inoreader", "9"); at != 615.5 {
		t.Errorf("re-saving dropped the position (%v)", at)
	}

	// Finishing (or starting over) forgets it, and the attribute goes with it.
	if _, err := reloaded.setPos("inoreader", "9", "https://ex.com/ep.mp3", 0); err != nil {
		t.Fatal(err)
	}
	if at, src := reloaded.pos("inoreader", "9"); at != 0 || src != "" {
		t.Errorf("zero should clear the position, got %v %q", at, src)
	}
	if page := renderSavedPage(t, reloaded); strings.Contains(page, "data-pos=") {
		t.Errorf("a cleared position should not render: %s", page)
	}

	// An item nobody saved has nowhere to keep one.
	if kept, err := reloaded.setPos("x", "404", "https://video.twimg.com/a.mp4", 30); kept || err != nil {
		t.Errorf("setPos on an unsaved item = %v, %v; want it dropped quietly", kept, err)
	}
}

// A YouTube embed's position is keyed "yt:<id>", which is not a URL — and the
// attribute must not be named as if it were one. html/template treats any
// attribute ending in "src" as a URL context and rewrites anything with an
// unknown scheme to #ZgotmplZ, which silently broke resuming for every embed.
func TestSavedPositionKeySurvivesTheTemplate(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	if err := store.add(core.Item{
		App: "inoreader", ID: "77", Title: "an episode with a clip",
		Body: "watch: https://www.youtube.com/watch?v=aqz-KE-bpKQ",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.setPos("inoreader", "77", "yt:aqz-KE-bpKQ", 615); err != nil {
		t.Fatal(err)
	}
	page := renderSavedPage(t, store)
	if strings.Contains(page, "ZgotmplZ") {
		t.Fatalf("the position key was sanitized away: %s", page)
	}
	if !strings.Contains(page, `data-pos="615" data-pos-key="yt:aqz-KE-bpKQ"`) {
		t.Fatalf("expected the embed's resume key intact: %s", page)
	}
}

// The feed shows it too: a card starred earlier resumes where it was left.
func TestFeedCardCarriesSavedPosition(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	it := core.Item{App: "x", ID: "50", Title: "clip", Video: "https://video.twimg.com/a.mp4"}
	if err := store.add(it, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.setPos("x", "50", "https://video.twimg.com/a.mp4", 42); err != nil {
		t.Fatal(err)
	}
	loader, err := newPageLoader("")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := loader.load()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	in := pageInput{items: []core.Item{it}, apps: []string{"x"}, now: time.Now(), saved: store}
	if err := tmpl.Execute(&b, buildPageData(in)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `data-pos="42"`) {
		t.Errorf("a saved item in the feed should resume too: %s", b.String())
	}
}

func TestUnmarkHandler(t *testing.T) {
	cache := newTestCache(t)
	now := time.Now()
	cache.upsert([]core.Item{{App: "x", ID: "50", Title: "post"}}, now)
	cache.markRead("x", []string{"50"}, now)

	post := func(values url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/unmark", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handleUnmark(rec, r, cache)
		return rec
	}

	rec := post(url.Values{"app": {"x"}, "id": {"50"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"changed":true`) {
		t.Fatalf("got %d %s, want the read reversed", rec.Code, rec.Body.String())
	}
	if cache.unreadCount() != 1 {
		t.Fatal("the reversed item should be back in the unread backlog")
	}
	rec = post(url.Values{"app": {"x"}, "id": {"50"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"changed":false`) {
		t.Fatalf("second reversal should be a no-op: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(url.Values{"app": {"x"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing id status = %d, want 400", rec.Code)
	}
}

func TestTagHandlerTogglesMultipleSavedTags(t *testing.T) {
	db, err := openFeedDB(filepath.Join(t.TempDir(), "feed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	saved, err := loadSavedDB(db)
	if err != nil {
		t.Fatal(err)
	}
	tags := loadTagsDB(db)
	it := core.Item{App: "reddit", ID: "saved", Title: "label me"}
	if err := saved.add(it, time.Now()); err != nil {
		t.Fatal(err)
	}

	post := func(app, id, tag, on string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"app": {app}, "id": {id}, "tag": {tag}, "on": {on}}
		r := httptest.NewRequest(http.MethodPost, "/tags", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handleTag(rec, r, tags, saved)
		return rec
	}

	for _, tag := range []string{"later", "useful"} {
		if rec := post(it.App, it.ID, tag, "1"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"on":true`) {
			t.Fatalf("adding %s = %d %s", tag, rec.Code, rec.Body.String())
		}
	}
	got, err := tags.all()
	if err != nil {
		t.Fatal(err)
	}
	if !itemHasTag(got, it.Key(), "later") || !itemHasTag(got, it.Key(), "useful") {
		t.Fatalf("stored tags = %v", got[it.Key()])
	}
	if rec := post(it.App, it.ID, "later", "0"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"on":false`) {
		t.Fatalf("removing later = %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(it.App, it.ID, "unknown", "1"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown tag status = %d, want 400", rec.Code)
	}
	if rec := post(it.App, "missing", "fun", "1"); rec.Code != http.StatusConflict {
		t.Fatalf("unsaved item status = %d, want 409", rec.Code)
	}
}

func TestMarkAllHandlerClearsFullFilteredBacklog(t *testing.T) {
	cache := newTestCache(t)
	now := time.Now()
	cache.upsert([]core.Item{
		{App: "x", ID: "1", Title: "keep"},
		{App: "reddit", ID: "2", Title: "clear"},
		{App: "reddit", ID: "3", Title: "clear too"},
	}, now)
	flusher := &markFlusher{cache: cache, wake: make(chan struct{}, 1)}
	form := url.Values{"app": {"reddit"}}
	req := httptest.NewRequest(http.MethodPost, "/mark-all", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()

	handleMarkAll(rec, req, cache, flusher, newSummarizer(cache), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"marked":2`) {
		t.Fatalf("got %d %s, want both filtered items marked", rec.Code, rec.Body.String())
	}
	left := cache.unread(now, "")
	if len(left) != 1 || left[0].App != "x" || left[0].ID != "1" {
		t.Fatalf("unread after filtered mark-all = %+v, want only x/1", left)
	}
	select {
	case <-flusher.wake:
	default:
		t.Fatal("mark-all should wake the upstream flusher")
	}
}

func TestMarkAllHandlerReadsBrowserFormData(t *testing.T) {
	cache := newTestCache(t)
	now := time.Now()
	cache.upsert([]core.Item{
		{App: "x", ID: "1", Title: "keep"},
		{App: "bilibili", ID: "2", Title: "clear"},
	}, now)
	flusher := &markFlusher{cache: cache, wake: make(chan struct{}, 1)}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("app", "bilibili"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mark-all", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()

	handleMarkAll(rec, req, cache, flusher, newSummarizer(cache), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"marked":1`) {
		t.Fatalf("got %d %s, want only bilibili marked", rec.Code, rec.Body.String())
	}
	left := cache.unread(now, "")
	if len(left) != 1 || left[0].App != "x" || left[0].ID != "1" {
		t.Fatalf("unread after multipart mark-all = %+v, want only x/1", left)
	}
}

func TestPosHandler(t *testing.T) {
	store := loadSaved(filepath.Join(t.TempDir(), "saved.json"))
	if err := store.add(core.Item{App: "x", ID: "50", Title: "clip"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	post := func(form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/pos", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handlePos(rec, r, store)
		return rec
	}

	rec := post(url.Values{"app": {"x"}, "id": {"50"}, "src": {"https://video.twimg.com/a.mp4"}, "secs": {"42.5"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("got %d %s, want the position kept", rec.Code, rec.Body.String())
	}
	if at, src := store.pos("x", "50"); at != 42.5 || src != "https://video.twimg.com/a.mp4" {
		t.Errorf("stored %v %q", at, src)
	}

	// Reported from the feed for something never starred: accepted, not stored.
	rec = post(url.Values{"app": {"reddit"}, "id": {"nope"}, "src": {"https://x/a.mp4"}, "secs": {"9"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Errorf("an unsaved item should be answered, not an error: %d %s", rec.Code, rec.Body.String())
	}

	// Junk is refused rather than written into the store.
	for _, bad := range []url.Values{
		{"id": {"50"}, "secs": {"1"}},                              // no app
		{"app": {"x"}, "secs": {"1"}},                              // no id
		{"app": {"x"}, "id": {"50"}, "secs": {"soon"}},             // not a number
		{"app": {"x"}, "id": {"50"}, "secs": {"-5"}},               // before the start
		{"app": {"x"}, "id": {"50"}, "secs": {"NaN"}},              // not a position
		{"app": {"x"}, "id": {"50"}, "secs": {"Inf"}},              // nor is this
		{"app": {"x"}, "id": {"50"}, "secs": {"1"}, "src": {long}}, // an unbounded src
	} {
		if rec := post(bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%v gave %d, want 400", bad, rec.Code)
		}
	}
	if at, _ := store.pos("x", "50"); at != 42.5 {
		t.Errorf("a refused report changed the stored position to %v", at)
	}
}

var long = strings.Repeat("u", maxPosSrc+1)

// Every logged-in service gets a chip, using the same label its cards do:
// there is one row of sources now, not a row of chips and a row of dots.
func TestEveryLoggedInServiceGetsAChip(t *testing.T) {
	p := renderPage(t, nil, []string{"inoreader", "reddit", "douban", "folo"}, nil, "following", "")
	for _, app := range []string{"inoreader", "reddit", "douban", "folo"} {
		if !strings.Contains(p, `data-kind="app" data-key="`+app+`"`) {
			t.Errorf("expected a chip for %s: %s", app, p)
		}
		if !strings.Contains(p, `>`+appLabel(app)+`<`) {
			t.Errorf("expected %s's chip to carry its card label %q", app, appLabel(app))
		}
	}
	if strings.Contains(p, `class="health"`) || strings.Contains(p, "hdot") {
		t.Error("the separate row of status dots should be gone")
	}
}

func TestRenderedItemsEviction(t *testing.T) {
	r := newRenderedItems()
	r.put([]core.Item{{App: "x", ID: "1", Title: "one"}})
	if _, ok := r.get("x", "1"); !ok {
		t.Fatal("rendered item should be retrievable")
	}
	if _, ok := r.get("x", "nope"); ok {
		t.Fatal("unknown item should miss")
	}
	// Overflowing the cap drops the oldest entries, not the newest.
	many := make([]core.Item, 0, maxRendered+10)
	for i := 0; i < maxRendered+10; i++ {
		many = append(many, core.Item{App: "reddit", ID: strconv.Itoa(i)})
	}
	r.put(many)
	if _, ok := r.get("x", "1"); ok {
		t.Error("oldest entry should have been evicted")
	}
	if _, ok := r.get("reddit", strconv.Itoa(maxRendered+9)); !ok {
		t.Error("newest entry should survive")
	}
}

// A source that arrives already sorted into streams — reddit's subreddits,
// inoreader's feeds — gets a second row of chips under the source row, which
// narrows the pick it sits beneath rather than replacing it.
func TestSubcategoryRow(t *testing.T) {
	items := []core.Item{
		{App: "reddit", ID: "1", Source: "r/golang", Title: "a"},
		{App: "reddit", ID: "2", Source: "r/ChatGPTCoding", Title: "b"},
		{App: "reddit", ID: "3", Source: "r/ChatGPTCoding", Title: "c"},
		{App: "reddit", ID: "4", Source: "r/rust", Title: "d"},
		{App: "x", ID: "5", Source: "@someone", Title: "e"},
	}
	tally := tallyItems(items)
	q := url.Values{"app": {"reddit"}}

	// Nothing to draw until a source that has them is the chip that is on.
	if got := subChips(tally, nil, nil, feedSel{}, url.Values{}); got != nil {
		t.Errorf("no pick, no second row: %+v", got)
	}
	if got := subChips(tally, nil, nil, feedSel{Kind: "app", Key: "x"}, url.Values{"app": {"x"}}); got != nil {
		t.Errorf("one account is the whole source, so there is nothing to pick: %+v", got)
	}
	if got := subChips(tally, nil, nil, feedSel{Kind: "type", Key: "video"}, url.Values{}); got != nil {
		t.Errorf("a type pick has no source to break down: %+v", got)
	}

	chips := subChips(tally, nil, nil, feedSel{Kind: "app", Key: "reddit"}, q)
	// Busiest first, alphabetical between ties, so the ones worth a tap are the
	// ones that survive the row being trimmed to a single line.
	want := []struct {
		key   string
		count int
	}{{"r/ChatGPTCoding", 2}, {"r/golang", 1}, {"r/rust", 1}}
	if len(chips) != len(want) {
		t.Fatalf("got %d chips, want %d: %+v", len(chips), len(want), chips)
	}
	for i, w := range want {
		if chips[i].Key != w.key || chips[i].Count != w.count {
			t.Errorf("chip %d = %s/%d, want %s/%d", i, chips[i].Key, chips[i].Count, w.key, w.count)
		}
		if chips[i].On {
			t.Errorf("nothing is picked yet, so %s should be off", chips[i].Key)
		}
	}
	// The link stacks on the source pick rather than replacing it.
	if chips[0].Href != "/?app=reddit&sub=r%2FChatGPTCoding" {
		t.Errorf("subcategory link should keep the source: %s", chips[0].Href)
	}

	// With one on, it is the way back to the whole source.
	on := subChips(tally, nil, nil, feedSel{Kind: "app", Key: "reddit", Sub: "r/golang"}, url.Values{"app": {"reddit"}, "sub": {"r/golang"}})
	for _, c := range on {
		if (c.Key == "r/golang") != c.On {
			t.Errorf("%s: On = %t", c.Key, c.On)
		}
		if c.On && c.Href != "/?app=reddit" {
			t.Errorf("tapping the one that is on hands the source back: %s", c.Href)
		}
	}
	// Its count is still the whole subcategory's, not what the narrowed page
	// carries, so the numbers hold still across a pick.
	if on[0].Count != 2 {
		t.Errorf("counts come from before the pick: %+v", on[0])
	}

	// One subcategory narrows nothing, so no row.
	lone := tallyItems([]core.Item{{App: "reddit", ID: "1", Source: "r/golang"}})
	if got := subChips(lone, nil, nil, feedSel{Kind: "app", Key: "reddit"}, q); got != nil {
		t.Errorf("a row of one is no choice at all: %+v", got)
	}
}

// The second layer is a query param of its own, read and written alongside the
// source pick it hangs off.
func TestSubcategoryQuery(t *testing.T) {
	sels := []struct {
		q    string
		want feedSel
	}{
		{"app=reddit&sub=r%2Fgolang", feedSel{Kind: "app", Key: "reddit", Sub: "r/golang"}},
		{"app=inoreader&sub=Hacker+News", feedSel{Kind: "app", Key: "inoreader", Sub: "Hacker News"}},
		{"app=x&sub=%40jeffreyhuber", feedSel{Kind: "app", Key: "x", Sub: "@jeffreyhuber"}},
		// A source with no streams of its own has nothing for it to mean.
		{"app=douban&sub=r%2Fgolang", feedSel{Kind: "app", Key: "douban"}},
		{"sub=r%2Fgolang", feedSel{}},
		{"type=video&sub=r%2Fgolang", feedSel{Kind: "type", Key: "video"}},
	}
	for _, c := range sels {
		q, err := url.ParseQuery(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := parseSel(q); got != c.want {
			t.Errorf("parseSel(%q) = %+v, want %+v", c.q, got, c.want)
		}
	}

	// Picking anything else drops it: it belonged to the source that is going.
	q := url.Values{"app": {"reddit"}, "sub": {"r/golang"}, "order": {"desc"}}
	if got := chipHref(q, feedSel{Kind: "app", Key: "inoreader"}); got != "/?app=inoreader&order=desc" {
		t.Errorf("another source, another set of streams: %s", got)
	}
	if got := chipHref(q, feedSel{}); got != "/?order=desc" {
		t.Errorf("clear should clear both layers: %s", got)
	}
	// ...but turning the feed around keeps it, the way it keeps the source.
	if got := orderHref(q, orderAsc); got != "/?app=reddit&order=desc&sub=r%2Fgolang" {
		t.Errorf("the order toggle is not a pick: %s", got)
	}

	// And it narrows the list.
	items := []core.Item{
		{App: "reddit", ID: "1", Source: "r/golang"},
		{App: "reddit", ID: "2", Source: "r/rust"},
		{App: "x", ID: "3", Source: "r/golang"}, // same name, another service
	}
	got := selectItems(items, feedSel{Kind: "app", Key: "reddit", Sub: "r/golang"})
	if len(got) != 1 || got[0].ID != "1" {
		t.Errorf("a subcategory only ever narrows its own source: %+v", got)
	}
}

// On x the second row is one chip per account: grouped by handle, labelled with
// the display name, and a repost counted against whoever wrote the post rather
// than filed under a stream of its own.
func TestXAccountChips(t *testing.T) {
	items := []core.Item{
		{App: "x", ID: "1", Source: "@jeffreyhuber", Author: "Jeff Huber"},
		{App: "x", ID: "2", Source: "🔁 @jeffreyhuber", Author: "Jeff Huber"},
		{App: "x", ID: "3", Source: "@simonw", Author: "Simon Willison"},
		{App: "x", ID: "4", Source: "@nobody"}, // arrived without a name
	}
	q := url.Values{"app": {"x"}}
	chips := subChips(tallyItems(items), nil, nil, feedSel{Kind: "app", Key: "x"}, q)
	want := []struct {
		key, label string
		count      int
	}{
		{"@jeffreyhuber", "Jeff Huber", 2},
		{"@nobody", "@nobody", 1},
		{"@simonw", "Simon Willison", 1},
	}
	if len(chips) != len(want) {
		t.Fatalf("got %d chips, want %d: %+v", len(chips), len(want), chips)
	}
	for i, w := range want {
		c := chips[i]
		if c.Key != w.key || c.Label != w.label || c.Count != w.count {
			t.Errorf("chip %d = %q/%q/%d, want %q/%q/%d", i, c.Key, c.Label, c.Count, w.key, w.label, w.count)
		}
	}
	if chips[0].Href != "/?app=x&sub=%40jeffreyhuber" {
		t.Errorf("chip href = %s", chips[0].Href)
	}

	// And picking one keeps the account's reposts with its own posts, while
	// x's For You stays a fetch rather than a slice of any of this.
	got := selectItems(items, feedSel{Kind: "app", Key: "x", Sub: "@jeffreyhuber"})
	if len(got) != 2 || got[0].ID != "1" || got[1].ID != "2" {
		t.Errorf("an account's reposts are its own stream: %+v", got)
	}
	if foryou := subChips(tallyItems(items), nil, nil, feedSel{Kind: "x", Key: "foryou"}, url.Values{"x": {"foryou"}}); foryou != nil {
		t.Errorf("For You is not the backlog to break down: %+v", foryou)
	}
}

// The row renders under the source row it narrows, with every chip sent and the
// trimming left to the page — only the laid-out row knows how many fit.
func TestSubcategoryRowRenders(t *testing.T) {
	items := []core.Item{
		{App: "reddit", ID: "1", Source: "r/golang", Title: "a"},
		{App: "reddit", ID: "2", Source: "r/ChatGPTCoding", Title: "b"},
	}
	page := renderInput(t, pageInput{
		items: items, total: len(items), apps: []string{"reddit"}, now: time.Now(),
		sel: feedSel{Kind: "app", Key: "reddit"}, query: url.Values{"app": {"reddit"}},
	})
	subs := strings.Index(page, `id="subs"`)
	if subs < 0 {
		t.Fatalf("no second row:\n%s", page)
	}
	if filters := strings.Index(page, `id="filters"`); filters > subs {
		t.Error("the second row belongs under the row it narrows")
	}
	for _, want := range []string{`data-kind="sub"`, `data-key="r/golang"`} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s:\n%s", want, page)
		}
	}
	// A card says which stream it came from, so reading takes that chip's number
	// down with the rest.
	if !strings.Contains(page, `data-sub="r/golang"`) {
		t.Errorf("cards should carry their subcategory:\n%s", page)
	}

	// Without a source pick there is no second row to draw.
	whole := renderInput(t, pageInput{
		items: items, total: len(items), apps: []string{"reddit"}, now: time.Now(), query: url.Values{},
	})
	if strings.Contains(whole, `id="subs"`) {
		t.Errorf("the whole list has no one source to break down:\n%s", whole)
	}
}

// An empty pick still draws the chips, and they come first: the note explains
// why the page is empty, and the row is what you act on to fix it.
func TestEmptyNoteSitsUnderTheChips(t *testing.T) {
	page := renderInput(t, pageInput{
		total: 0, apps: []string{"reddit", "x"}, now: time.Now(),
		sel: feedSel{Kind: "app", Key: "reddit"}, query: url.Values{"app": {"reddit"}},
	})
	chips, note := strings.Index(page, `id="filters"`), strings.Index(page, "Nothing unread from that chip.")
	if chips < 0 || note < 0 {
		t.Fatalf("want both a chip row and a note:\n%s", page)
	}
	if note < chips {
		t.Error("the note belongs under the chips, not over them")
	}
}

// The chips live in a dialog, so the header button is what says which ones are
// on: the source and the stream under it.
func TestFilterButtonShowsThePick(t *testing.T) {
	page := renderInput(t, pageInput{
		items: []core.Item{
			{App: "reddit", ID: "1", Source: "r/golang", Title: "a"},
			{App: "reddit", ID: "2", Source: "r/rust", Title: "b"},
		},
		total: 2, apps: []string{"reddit"}, now: time.Now(),
		sel: feedSel{Kind: "app", Key: "reddit", Sub: "r/golang"}, query: url.Values{"app": {"reddit"}, "sub": {"r/golang"}},
	})
	open, dlg := strings.Index(page, `id="filtersOpen"`), strings.Index(page, `id="filtersdlg"`)
	if open < 0 || dlg < 0 {
		t.Fatalf("want a button and the dialog it opens:\n%s", page)
	}
	button := page[open : strings.Index(page[open:], "</button>")+open]
	if !strings.Contains(button, `>r/golang</span>`) {
		t.Errorf("the button should name the stream that is on:\n%s", button)
	}
}

// A page narrowed to one stream cannot be recounted into a number about the
// whole source, so the source chip walks down from what the server sent by
// what has been read since — otherwise reading moves the header and the
// subcategory chip and leaves the source chip stuck.
func TestSourceChipFollowsReadingUnderASubcategory(t *testing.T) {
	items := []core.Item{
		{App: "reddit", ID: "1", Source: "r/golang", Title: "a"},
		{App: "reddit", ID: "2", Source: "r/golang", Title: "b"},
	}
	deep := tallyItems(append(items,
		core.Item{App: "reddit", ID: "3", Source: "r/rust", Title: "c"},
		core.Item{App: "reddit", ID: "4", Source: "r/rust", Title: "d"},
	))
	page := renderInput(t, pageInput{
		items: items, total: len(items), apps: []string{"reddit"}, now: time.Now(),
		sel:   feedSel{Kind: "app", Key: "reddit", Sub: "r/golang"},
		tally: &deep, query: url.Values{"app": {"reddit"}, "sub": {"r/golang"}},
	})
	// The source chip states the whole source, not the stream on the page.
	if !strings.Contains(page, `data-key="reddit" data-on="1" title="reddit: live"><span class="chip" style="background:#ff6b33">rdt</span><span class="fn ok">4</span>`) {
		t.Errorf("the source chip counts the whole source:\n%s", page)
	}
	for _, want := range []string{
		"chip.dataset.n0 = n.textContent", // the baseline, stashed before anything writes over it
		"article.card.read",               // ...and what comes off it
	} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %s from the recount", want)
		}
	}
}

// Mark-all under a briefing clears what that briefing read and nothing else:
// the whole feed's is capped, so the pick behind it holds items it never
// mentioned, and items that landed since it ran were never in it either.
func TestMarkAllUnderABriefingClearsOnlyWhatItRead(t *testing.T) {
	cache := newTestCache(t)
	now := time.Now()
	cache.upsert([]core.Item{
		{App: "reddit", ID: "1", Title: "summarized", At: now.Add(-2 * time.Hour)},
		{App: "x", ID: "2", Title: "summarized too", At: now.Add(-time.Hour)},
	}, now)
	sum := testSummarizer(t, cache, func(context.Context, string) (string, error) { return "a briefing", nil })
	post(t, sum, "app=all")
	if j := settled(t, sum, allApp); j.Count != 2 {
		t.Fatalf("job = %+v, want both items read", j)
	}
	// A sweep lands one after the run: nobody has been told about it.
	cache.upsert([]core.Item{{App: "folo", ID: "3", Title: "arrived after", At: now}}, now.Add(time.Minute))

	flusher := &markFlusher{cache: cache, wake: make(chan struct{}, 1)}
	form := url.Values{"brief": {allApp}}
	req := httptest.NewRequest(http.MethodPost, "/mark-all", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handleMarkAll(rec, req, cache, flusher, sum, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"marked":2`) {
		t.Fatalf("got %d %s, want the two it read marked", rec.Code, rec.Body.String())
	}
	left := cache.unread(now.Add(time.Minute), "")
	if len(left) != 1 || left[0].ID != "3" {
		t.Fatalf("unread after = %+v, want the item that arrived since", left)
	}

	// A briefing the server no longer has is a refusal, not a feed cleared by
	// something nobody read.
	req = httptest.NewRequest(http.MethodPost, "/mark-all", strings.NewReader("brief=folo"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handleMarkAll(rec, req, cache, flusher, sum, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d %s, want 404", rec.Code, rec.Body.String())
	}
	if len(cache.unread(now.Add(time.Minute), "")) != 1 {
		t.Error("a refused mark-all must clear nothing")
	}
}

// A briefing lives in the tab that rendered it, while the server's job is only
// ever the latest run of that source: reading a long one and then finding the
// re-run behind it timed out must not leave mark-all unable to clear what you
// have just read. The page says which run it is looking at, and a run the server
// has no ids for is still refused.
func TestMarkAllUnderABriefingOutlivesALaterRun(t *testing.T) {
	cache := newTestCache(t)
	now := time.Now()
	cache.upsert([]core.Item{
		{App: "reddit", ID: "1", Title: "summarized", At: now.Add(-2 * time.Hour)},
		{App: "x", ID: "2", Title: "summarized too", At: now.Add(-time.Hour)},
	}, now)
	runs := 0
	sum := testSummarizer(t, cache, func(context.Context, string) (string, error) {
		runs++
		if runs > 1 {
			return "", errors.New("the summary took longer than 5m0s")
		}
		return "a briefing", nil
	})
	post(t, sum, "app=all")
	read := settled(t, sum, allApp)
	if read.State != "done" || read.Generated == "" {
		t.Fatalf("job = %+v, want a finished briefing with a stamp", read)
	}
	// "again", or another tab's tap, and this one fails: the briefing on screen
	// is still the one that was read.
	post(t, sum, "app=all")
	if j := settled(t, sum, allApp); j.State != "failed" {
		t.Fatalf("second run = %+v, want it failed", j)
	}

	flusher := &markFlusher{cache: cache, wake: make(chan struct{}, 1)}
	form := url.Values{"brief": {allApp}, "gen": {read.Generated}}
	req := httptest.NewRequest(http.MethodPost, "/mark-all", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handleMarkAll(rec, req, cache, flusher, sum, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"marked":2`) {
		t.Fatalf("got %d %s, want the briefing's two items marked", rec.Code, rec.Body.String())
	}
	if left := cache.unread(now, ""); len(left) != 0 {
		t.Fatalf("unread after = %+v, want the briefing's items cleared", left)
	}

	form = url.Values{"brief": {allApp}, "gen": {"2020-01-01T00:00:00Z"}}
	req = httptest.NewRequest(http.MethodPost, "/mark-all", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handleMarkAll(rec, req, cache, flusher, sum, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d %s, want a run the server never wrote refused", rec.Code, rec.Body.String())
	}
}

// Sound is the one preference that is not the page's: the setting is the
// default every player starts at, and a card's own mute button overrides it for
// that card alone, so the next card is silent again.
func TestMuteDefaultAndPerCardOverride(t *testing.T) {
	page := renderPage(t, []core.Item{
		{App: "x", ID: "1", Title: "a clip", Video: "https://video.twimg.com/a.mp4"},
	}, []string{"x"}, nil, "following", "")
	if !strings.Contains(page, `<span>start every player muted</span><input id="muteDefault" type="checkbox">`) {
		t.Error("settings should carry the default")
	}
	if !strings.Contains(page, `localStorage.setItem('tui:muted', MUTED ? '1' : '0')`) {
		t.Error("the default should outlive the tab")
	}
	// The card's button says "this item", and what it writes is on the card.
	if !strings.Contains(page, `title="sound for this item"`) {
		t.Error("the card's mute is about the card")
	}
	if !strings.Contains(page, `if (card) card.dataset.mute = mutedFor(card) ? '0' : '1';`) {
		t.Error("the override should live on the card it is about")
	}
	// ...and every player asks the card it is in, not the page.
	for _, line := range []string{
		`v.muted = mutedFor(cardOf(v));`,
		`a.muted = mutedFor(cardOf(a));`,
		`if (p.mute && p.unMute){ if (mutedFor(p._posCard)) p.mute(); else p.unMute(); }`,
	} {
		if !strings.Contains(page, line) {
			t.Errorf("expected %q", line)
		}
	}
}

// A deck that runs out reloads for the next window. Without a tail of what you
// have already read, that reload would take the way back with it: the card you
// just dealt would be gone from the page and the back arrow dead on arrival.
func TestDeckCarriesWhatYouAlreadyRead(t *testing.T) {
	behind := []core.Item{{App: "x", ID: "old1", Title: "read one"}, {App: "x", ID: "old2", Title: "read two"}}
	items := []core.Item{{App: "x", ID: "1", Title: "unread one"}}
	p := renderInput(t, pageInput{
		items: items, behind: behind, total: 3, apps: []string{"x"}, now: time.Now(), swipe: true,
	})
	if !strings.Contains(p, `data-deckstart="2"`) {
		t.Fatalf("the deck should start past its history: %s", p)
	}
	if !strings.Contains(p, `var at = Math.min(DECK_START, cards.length);`) {
		t.Error("the deck should open on the first unread card, not the first card")
	}
	// Read, and marked as history so nothing recounts them.
	if !strings.Contains(p, `<article class="card read" data-app="x" data-id="old1"`) ||
		!strings.Contains(p, `data-id="old1" data-type="text" data-sub="" data-history="1"`) {
		t.Errorf("history cards should render read and flagged: %s", p)
	}
	// In front of the unread ones, in the order they were read.
	one, two, unread := strings.Index(p, `data-id="old1"`), strings.Index(p, `data-id="old2"`), strings.Index(p, `data-id="1"`)
	if !(one < two && two < unread) {
		t.Errorf("history should lead the deck oldest read first: %d %d %d", one, two, unread)
	}
}

// The history is behind you, not in the backlog: it left the counts when it was
// read, and a page that counted it again would report the backlog twice.
func TestDeckHistoryStaysOutOfTheCounts(t *testing.T) {
	behind := []core.Item{{App: "x", ID: "old1", Title: "read one"}}
	items := []core.Item{{App: "x", ID: "1", Title: "unread one"}}
	d := buildPageData(pageInput{
		items: items, behind: behind, total: 1, apps: []string{"x"}, now: time.Now(), swipe: true,
	})
	if d.Unread != 1 {
		t.Fatalf("unread = %d, want 1: a read card is not backlog", d.Unread)
	}
	if d.More {
		t.Error("history is not another window of the backlog")
	}
	p := renderInput(t, pageInput{
		items: items, behind: behind, total: 1, apps: []string{"x"}, now: time.Now(), swipe: true,
	})
	if !strings.Contains(p, `document.querySelectorAll('article.card.read:not([data-history])')`) {
		t.Error("the chip recount should skip history cards for good, not just while they are read")
	}
}

// The list has no need of a history tail: a read card stays in place there,
// greyed, and scrolling up is the way back.
func TestDeckBehindOnlyFillsTheDeck(t *testing.T) {
	c := newTestCache(t)
	now := time.Now()
	var all []core.Item
	for i := 0; i < deckHistory+5; i++ {
		all = append(all, item("x", fmt.Sprint(i), "x"))
	}
	all = append(all, item("reddit", "r1", "r"))
	c.upsert(all, now)
	for i := 0; i < deckHistory+5; i++ {
		c.markRead("x", []string{fmt.Sprint(i)}, now.Add(time.Duration(i)*time.Second))
	}
	c.markRead("reddit", []string{"r1"}, now.Add(time.Hour))

	unread := func(e *feedEntry) bool { return !e.skipped() }
	if got := deckBehind(c, now, false, feedSel{}, unread); got != nil {
		t.Fatalf("the list asked for %d history cards, want none", len(got))
	}
	got := deckBehind(c, now, true, feedSel{}, unread)
	if len(got) != deckHistory {
		t.Fatalf("history = %d cards, want the cap of %d", len(got), deckHistory)
	}
	// The cap keeps the most recent, and reddit's read is the last of them.
	if got[len(got)-1].ID != "r1" {
		t.Errorf("history should end on the last thing read, got %q", got[len(got)-1].ID)
	}
	// A chip's page carries that chip's history and nobody else's.
	got = deckBehind(c, now, true, feedSel{Kind: "app", Key: "reddit"}, unread)
	if len(got) != 1 || got[0].ID != "r1" {
		t.Fatalf("a narrowed deck = %+v, want reddit's read alone", got)
	}
}

// The sift's rungs, "for me" and "gist" count the same cards the source and type
// chips do, so reading an item has to come off all of them at once.
func TestSiftChipsCountDownWhileReading(t *testing.T) {
	it := core.Item{App: "hn", ID: "1", Title: "a", Rank: 2, Gisted: true, Matched: true}
	p := renderInput(t, pageInput{
		items: []core.Item{it}, total: 1, apps: []string{"hn"}, now: time.Now(),
	})
	if !strings.Contains(p, `data-rank="click" data-gistready="1" data-mine="mine"`) {
		t.Fatalf("a card should wear the chips it is counted by: %s", p)
	}
	if !strings.Contains(p, `var gone = {app:{}, type:{}, sub:{}, rank:{}, mine:{}, gist:{}, pinned:{}, all:0};`) ||
		!strings.Contains(p, `['rank','mine'].forEach(function(k){`) {
		t.Error("the recount should have a bucket per chip axis")
	}
}

// A few chips stay over the first card, in their own order, as well as in the
// dialog; the sparkle is the dialog's alone.
func TestQuickRowKeepsTheFewOnTop(t *testing.T) {
	page := renderInput(t, pageInput{
		items: []core.Item{
			{App: "reddit", ID: "1", Title: "a", Video: "https://v.example/a.mp4"},
			{App: "reddit", ID: "2", Title: "b"},
			{App: "reddit", ID: "3", Title: "c", Audio: "https://ex.com/ep.mp3"},
		},
		total: 3, apps: []string{"reddit"}, now: time.Now(), query: url.Values{},
	})
	start := strings.Index(page, `id="quick"`)
	if start < 0 {
		t.Fatalf("no quick row:\n%s", page)
	}
	row := page[start : strings.Index(page[start:], "</div>")+start]
	last := -1
	for _, want := range []string{`data-key="all"`, `data-key="digest"`, `data-key="gist"`, `data-key="video"`, `data-key="audio"`} {
		i := strings.Index(row, want)
		if i < 0 {
			t.Fatalf("quick row missing %s:\n%s", want, row)
		}
		if i < last {
			t.Errorf("%s is out of order:\n%s", want, row)
		}
		last = i
	}
	for _, not := range []string{`/?saved=1`, `data-key="text"`, `data-key="reddit"`, `fsum`} {
		if strings.Contains(row, not) {
			t.Errorf("quick row should not carry %s:\n%s", not, row)
		}
	}
	if head := page[strings.Index(page, "<header>"):strings.Index(page, "</header>")]; !strings.Contains(head, `id="savedlink" href="/?saved=1"`) {
		t.Errorf("the saved chip should sit in the header:\n%s", head)
	}
	if !strings.Contains(page[strings.Index(page, `id="filtersdlg"`):], `data-key="video"`) {
		t.Error("the dialog should still hold the quick chips")
	}
}

func TestRenderCardWeiboMedia(t *testing.T) {
	const clip = "https://f.video.weibocdn.com/o0/a.mp4?label=mp4_hd&Expires=1"
	it := core.Item{App: "weibo", ID: "1", Title: "t", URL: "https://m.weibo.cn/detail/1", Video: clip,
		Poster: "https://wx3.sinaimg.cn/orj480/p.jpg", Images: []string{"https://wx2.sinaimg.cn/mw2000/a.jpg"}}
	out := renderCard(t, it)
	for _, want := range []string{"/clip?u=https%3A%2F%2Ff.video.weibocdn.com", "/img?u=https%3A%2F%2Fwx3.sinaimg.cn", "/img?u=https%3A%2F%2Fwx2.sinaimg.cn"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card has no %s", want)
		}
	}
	if strings.Contains(out, `="https://wx`) || strings.Contains(out, `="https://f.video`) || strings.Contains(out, "/dl?") {
		t.Errorf("the browser is sent to weibo's own hosts, or /dl to a clip it refuses: %s", out)
	}
	it.Quote = &core.Quote{Source: "q", URL: "https://m.weibo.cn/detail/2", Video: clip}
	if c := buildCard(it, false, clips{}); c.KeepSrc != it.URL || c.Quote.KeepSrc != it.Quote.URL || !strings.HasSuffix(c.Quote.Keep, "&dl=1") {
		t.Errorf("kept from %q, quote from %q via %q", c.KeepSrc, c.Quote.KeepSrc, c.Quote.Keep)
	}
	for _, bad := range []string{"http://f.video.weibocdn.com/a", "https://evil.example/a", "https://f.video.weibocdn.com.evil.example/a", ""} {
		rec := httptest.NewRecorder()
		handleClip(rec, httptest.NewRequest("GET", "/clip?u="+url.QueryEscape(bad), nil))
		if rec.Code != 400 {
			t.Errorf("%q = %d, want it refused", bad, rec.Code)
		}
	}
	if u, err := parseImageURL("https://wx2.sinaimg.cn/a.jpg"); err != nil {
		t.Error(err)
	} else if req, _ := imageRequest(context.Background(), u); !strings.Contains(req.Header.Get("Referer"), "weibo") {
		t.Errorf("Referer = %q", req.Header.Get("Referer"))
	}
}

func TestLinkifyIMDbIDs(t *testing.T) {
	link := func(id string) string {
		return `<a class="link" href="https://www.imdb.com/title/` + id + `/" target="_blank" rel="noopener" title="https://www.imdb.com/title/` + id + `/">` + id + `</a>`
	}
	for in, want := range map[string]string{
		"又名: 牛头怪\nIMDb: tt37118301\n片长":                          "<p>又名: 牛头怪<br>\nIMDb: " + link("tt37118301") + "<br>\n片长</p>\n",
		"看tt0111161，tt0068646。":                                  "<p>看" + link("tt0111161") + "，" + link("tt0068646") + "。</p>\n",
		"**tt0111161**":                                          "<p><strong>" + link("tt0111161") + "</strong></p>\n",
		"`tt0111161`":                                            "<p><code>tt0111161</code></p>\n",
		"att0111161 tt011116 tt011116199 tt0111161x a/tt0111161": "<p>att0111161 tt011116 tt011116199 tt0111161x a/tt0111161</p>\n",
	} {
		if got := linkify(in); got != want {
			t.Errorf("%q\n got %s\nwant %s", in, got, want)
		}
	}
	for _, in := range []string{"https://www.imdb.com/title/tt0111161/", "[film](https://a.example/tt0111161)", "[tt0111161](https://a.example/)"} {
		if got := linkify(in); strings.Count(got, "<a ") != 1 {
			t.Errorf("%q was linked twice: %s", in, got)
		}
	}
	for n := 7; n <= 15; n++ {
		if got := preview("IMDb: tt37118301 and more", n); strings.Contains(got, "<a ") || !strings.Contains(got, "IMDb:") {
			t.Errorf("clipped at %d: %s", n, got)
		}
	}
	if got := preview("IMDb: tt37118301 and more", 16); !strings.Contains(got, link("tt37118301")) {
		t.Errorf("clipped after the id: %s", got)
	}
}

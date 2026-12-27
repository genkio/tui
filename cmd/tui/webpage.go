package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/genkio/tui/core"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	goldmarkhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// The page markup/CSS/JS lives in page.tmpl, embedded so the release stays a
// single self-contained binary. --dev re-reads the file per request instead.
//
//go:embed page.tmpl
var pageSrc string

// pageLoader hands out the parsed page template: the embedded copy parsed once
// for normal runs, or a fresh re-read of devPath on every call under --dev so
// template edits show up on browser refresh without a rebuild.
type pageLoader struct {
	devPath string
	tmpl    *template.Template
}

func newPageLoader(devPath string) (*pageLoader, error) {
	if devPath != "" {
		return &pageLoader{devPath: devPath}, nil
	}
	t, err := template.New("page").Parse(pageSrc)
	if err != nil {
		return nil, fmt.Errorf("embedded page.tmpl: %w", err)
	}
	return &pageLoader{tmpl: t}, nil
}

func (l *pageLoader) load() (*template.Template, error) {
	if l.devPath == "" {
		return l.tmpl, nil
	}
	src, err := os.ReadFile(l.devPath)
	if err != nil {
		return nil, err
	}
	return template.New("page").Parse(string(src))
}

// allApp is the whole feed: the first chip in the row, which is the way back
// from a pick, and the key its sparkle asks for a briefing under. It is not a
// service and never will be — no plugin is called this — so it can stand for
// every one of them without colliding with any.
const allApp = "all"

// feedSel is the chip that is on. At most one is, because a pick is a page load
// of that chip's items and nothing else: Kind is "app", "type", or "" for the
// whole list.
//
// Sub is the one thing that stacks on top of a pick rather than replacing it:
// with a source chip on, the row under it narrows that source further — to one
// subreddit, to one rss feed. It means nothing without an app pick to sit on.
type feedSel struct {
	Kind string
	Key  string
	Sub  string
}

func (s feedSel) on() bool { return s.Kind != "" }

// String names the pick for the page's own script, which needs to know only
// whether one is on and which chip it was.
func (s feedSel) String() string {
	if !s.on() {
		return ""
	}
	return s.Kind + ":" + s.Key
}

// feedTally counts a list along the axes the chips slice it by. Taken before a
// pick narrowed the page, so every chip still states what picking it would
// bring rather than what is left after the current one.
type feedTally struct {
	apps  map[string]int
	types map[string]int
	// The sift's ladder: rung -> how many items sit on it. Empty on a list
	// nothing has judged, which is how the row knows not to draw the group.
	ranks map[int]int
	// How many items have a discussion read and waiting under them, how many
	// digests a fetch has written and nobody has cleared, and how many items
	// answer something on the reader's own list.
	gists   int
	digests int
	matched int
	// Every item ever set aside for its discussion, read or not: the gist chip
	// stays while any is left to go back to.
	gistsKept int
	// Everything unread the pinned chips catch, skipped items included.
	pinned int
	// app -> subcategory -> count, for the services that have one (see subApps).
	// Nested rather than flat because two services can name a stream the same
	// thing, and a subcategory only ever narrows its own source.
	subs map[string]map[string]subCount
}

// subCount is one subcategory's tally: how many items it holds, and the name to
// wear on its chip, which is not always the key it is grouped under (x groups by
// handle and shows the display name).
type subCount struct {
	label string
	n     int
}

func newTally() feedTally {
	return feedTally{apps: map[string]int{}, types: map[string]int{}, ranks: map[int]int{}, subs: map[string]map[string]subCount{}}
}

func (t feedTally) addSub(app, source, author string) {
	key := subKey(app, source)
	if t.subs == nil || !subApps[app] || key == "" {
		return
	}
	if t.subs[app] == nil {
		t.subs[app] = map[string]subCount{}
	}
	s := t.subs[app][key]
	s.n++
	if s.label == "" {
		s.label = subLabel(app, source, author)
	}
	t.subs[app][key] = s
}

// tallyItems counts a whole list; the feed hands this in from before it applied
// the pick.
func tallyItems(items []core.Item) feedTally {
	t := newTally()
	for _, it := range items {
		t.apps[it.App]++
		t.types[itemType(it)]++
		if it.Rank > 0 {
			t.ranks[it.Rank]++
		}
		if it.Gisted {
			t.gists++
		}
		if it.Matched {
			t.matched++
		}
		t.addSub(it.App, it.Source, it.Author)
	}
	return t
}

// unread is the whole list's size, which is what the header counts: the chips
// slice it up, but that number is every source's backlog whichever chip is on.
func (t feedTally) unread() int {
	n := 0
	for _, c := range t.apps {
		n += c
	}
	return n
}

func tallyCards(cards []cardData) feedTally {
	t := newTally()
	for _, c := range cards {
		t.apps[c.App]++
		t.types[c.Type]++
		if c.Rank > 0 {
			t.ranks[c.Rank]++
		}
		if c.Gisted {
			t.gists++
		}
		if c.Matched {
			t.matched++
		}
		t.addSub(c.App, c.Source, c.Author)
	}
	return t
}

// pageInput is everything a render needs; a struct because the feed view and
// the saved view fill in different halves of it.
type pageInput struct {
	items []core.Item
	// The deck's history tail: items already read, rendered behind the first
	// unread card so the back arrow still reaches them (see deckBehind). Never
	// part of the counts — they left those when they were read.
	behind       []core.Item
	total        int // everything the pick matched, of which items is at most a window
	apps         []string
	failed       []string
	now          time.Time
	sel          feedSel
	tally        *feedTally // the chip counts from before sel narrowed items; nil when it didn't
	query        url.Values // this page's query, which the chip links are built from
	warn         string
	staleLogins  []string
	saved        *savedStore
	tags         map[string][]string
	tagFilters   []filterChip
	pins         []pin
	commentSubs  []string          // the subreddits whose comments are fetched
	streams      map[string]string // the picked source's subcategories, empty ones included, by key
	savedView    bool
	savedCompact bool
	// The block list, on every view: the header counts it from the feed and the
	// saved list, and the blocked view renders it.
	block       *blocker
	blockedView bool
	// The reader's own list of subjects, as the settings textarea shows it.
	interests string
	// What the sift set aside: skippedView is that pile being the page, and
	// worth is what each item on the page was given, by feed key, which is what
	// the best-first order sorts on and what a card wears.
	skippedView bool
	skipped     int
	worth       map[string]float64
	// The feed's own unread, for the all chip on the saved, skipped and blocked
	// pages, whose tally is of the pile.
	feedUnread int
	// A search or a question, and what it came to (see handleSearch).
	search *searchPage
	// One item on a page of its own, reached by its own URL (see itemHref).
	itemView bool
	// ?summary=1: open this source's briefing rather than its cards, which is
	// where a finished icon on another page sends you.
	summaryOpen bool
	// The summary chip: the digest waiting to be read, nil when the pile is
	// empty, and whether a run is writing one right now.
	digestView    bool
	digest        *digestData
	digestRunning bool
	digestPrev    string
	// The language the server writes those in, which the browser checks its own
	// setting against: a fetch has nobody to ask, so the page has to have said.
	sumLang  string
	swipe    bool   // this request's layout: one card at a time instead of the scrolling feed
	order    string // "asc", "desc" or "best", which the header's toggle cycles
	updated  time.Time
	fetching bool // a sweep is in flight, so the count is about to move
	capped   bool // a service's backlog runs deeper than the sweep reached
}

type pageData struct {
	// What the tab (and a link preview elsewhere) says this page is. The feed
	// and its two side lists are all "all"; an item on its own page says which
	// item it is, since that URL is the one that gets sent to somebody.
	HeadTitle string
	// Every source's unread, whichever chip is on: the chips already say what
	// each of them holds, so the header saying the same thing over again would
	// leave nothing stating the whole. JS decrements it in place.
	Unread        int
	Total         int  // everything the current pick matched, before client windowing
	More          bool // ...and there is another client window after this one
	Capped        bool // even the backlog is short of the truth; render it as "N+"
	Updated       string
	Fetching      bool
	Saved         int  // size of the saved list, in the header and its link
	SavedView     bool // rendering the saved list rather than the live feed
	SavedCompact  bool
	SavedModeHref string
	TagSelected   bool
	// The block list. Blocked is its size, in the header and its link on every
	// view; Keywords is how many words fill it, and KeywordText is those words
	// as the modal's textarea shows them — one per line, blocked view only.
	Blocked     int
	BlockedView bool
	// The skipped pile: its size, in the header and its link on every feed view,
	// and whether it is what this page is showing.
	Skipped      int
	SkippedView  bool
	Search       *searchPage
	Scope        searchScope // what the search dialog has ticked
	ItemView     bool        // one item, on its own URL
	ClearBlocked bool
	Keywords     int
	KeywordText  string
	// The reader's own list of subjects, in the settings dialog's textarea.
	Interests string
	Swipe     bool // deck of one card at a time, swiped through
	// How many of the deck's cards are history: the ones already read, which the
	// deck starts past. Zero everywhere else.
	DeckStart int
	BulkMark  bool // the cached backlog can clear the whole pick server-side
	// Where to go for the other layout, blank on the views that have no say
	// (saved, blocked, nothing logged in).
	DeckHref string
	// Which way the feed runs, and the page for the next way round. SortHref is
	// blank on the views the toggle has no say over (saved, blocked), which is
	// how the template knows not to draw it; the other three are the word, the
	// glyph and the hover for the order the page is in now.
	Asc       bool // not newest first, which is all the deck and the briefing ask
	SortHref  string
	SortWord  string
	SortMark  string
	SortTitle string
	Warn      string
	// The services behind Warn, each with a link to sign in to it again, and
	// every one the settings dialog offers the same for.
	StaleLogins []string
	Logins      []string
	HasApps     bool
	Sel         string // the chip that is on ("app:x"), blank for the whole list
	// Whose briefing this page has room for — a source, or "all" for the whole
	// feed — and whether to open it on arrival (?summary=1, which is where a done
	// icon on another page sends you). A briefing goes in place of the cards it is
	// of, so the page that can hold one is the page showing those cards and no
	// others.
	SummaryApp  string
	SummaryOpen bool
	// The summary chip's own page: one digest, its two controls, and nothing
	// else. Digest is nil when there is none waiting, which is the ordinary
	// state of a backlog that has been read through.
	DigestView    bool
	Digest        *digestData
	DigestRunning bool
	DigestPrev    string // the digest before this one, or the last one when none is waiting
	// What the server would write the next automatic summary in, so the page can
	// say so when its own setting disagrees.
	SumLang string
	Filters []filterGroup
	// Where the saved, skipped or blocked chip goes while its pile is the page.
	PileHref string
	// The second row: this source's subcategories, busiest first. Only ever
	// filled when a source chip that has them is the one on.
	Subs []filterChip
	// How many of Subs are empty, and whether any is not: a row with nothing to
	// show yet must not clear the rest of the dialog out of its way.
	EmptySubs int
	SubsShown bool
	// The filter dialog's pin button: whether the pick is one that can be
	// pinned, and whether it already is.
	CanPin bool
	Pinned bool
	// Its comments button, drawn for a subreddit alone.
	CanComments bool
	Comments    bool
	// The chips that are on, for the header button that opens the row: the row
	// lives in a dialog now, so this is what still says what the page is.
	Picked []filterChip
	// The few chips worth a tap without opening the dialog, kept over the first
	// card as the whole row used to be. They are in the dialog as well.
	Quick      []filterChip
	Cards      []cardData
	TagFilters []filterChip
	SavedTags  map[string][]string
	TagOptions []string
}

// filterGroup is one axis a list can be narrowed along. Its chips are all
// alternatives now: picking one is a page of that chip's items, so the groups
// are only a matter of where the row breaks.
type filterGroup struct {
	Chips []filterChip
	// A pile that is a page of its own rather than a slice of this one: drawn
	// with the saved, skipped and blocked chips instead of among the filters.
	Pile bool
	// The sources: the one group left in the dialog while a source's
	// subcategories are up.
	Sources bool
}

type filterChip struct {
	Kind   string // "app" or "type", the axis this chip picks along
	Key    string
	Label  string
	Color  string // the source's own chip color; blank for the content types
	Count  int
	Href   string // the page this chip loads; the one already on links back to the whole list
	On     bool
	Hidden bool
	// The source's name in words, for the briefing icon beside it: the chip's
	// own label is a glyph, and x's two timelines share it (see appSaying).
	Says string
	// This chip carries the icon that asks for a briefing over the source's
	// backlog, which is only a thing a source with a backlog has. It makes the
	// chip a pair rather than a link: the label picks, the icon summarizes.
	Summarize bool
	// The whole feed's chip, over a backlog a sweep could not reach the end of:
	// its count is short of the truth and is drawn "812+" to say so.
	Capped bool
	// A source chip is also that service's status light: its count is drawn
	// green when the last sweep worked and red when it didn't, which is the job
	// the header's separate row of dots used to do. Empty for a chip that isn't
	// a service (the content types, and the saved list, which is read off disk).
	State string // "ok", "bad", or ""
	Title string // what the state means, for a hover or long press
	Pile  bool   // drawn as a page of its own (the quick row's copy of a pile chip)
	// The whole pile, read or not, drawn after the count as "0/12": the gist
	// chip's count is what is waiting, and this is what is there to go back to.
	Of int
	// A source or subcategory the reader pinned.
	Pinned bool
	// A subcategory with nothing unread, drawn only when the dialog's toggle
	// asks for those.
	Empty bool
}

// quickChips are the ones kept over the first card, in the order they sit
// there. Saved sits in the header instead, beside the filter button.
var quickChips = []struct{ kind, key string }{
	{allApp, allApp}, {"pinned", "pinned"}, {"mine", "mine"}, {"digest", "digest"}, {"gist", "gist"},
	{"type", "video"}, {"type", "short"}, {"type", "audio"},
}

func quickRow(filters []filterGroup) []filterChip {
	var out []filterChip
	for _, q := range quickChips {
		for _, g := range filters {
			for _, c := range g.Chips {
				if c.Kind == q.kind && c.Key == q.key {
					// The sparkle stays in the dialog: one briefing control per source.
					c.Summarize, c.Pile = false, g.Pile
					// The pile read through is a place to go back to, which the
					// dialog is for; over the cards the chip only says something is
					// waiting.
					if c.Kind == "gist" {
						c.Of, c.Hidden = 0, c.Count == 0 && !c.On
					}
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// digestData is the digest the summary chip shows: what it read, when, how
// many are behind it, and the prose itself, already rendered from the model's
// Markdown when the run landed.
type digestData struct {
	ID      int64
	Count   int
	When    string
	Waiting int
	HTML    template.HTML
	// The stamp behind When, for the page to watch: a retry is finished when the
	// digest on screen carries a different one. Telling that from a fetch's own
	// run, which lands behind this one and changes nothing here, is the whole of
	// what the page needs to know while it waits.
	Stamp   string
	Running bool // a run is going: this digest may be about to be rewritten
	// One next has already cleared, which prev went back to: read again, so its
	// next is a link to the one after it rather than a clear, and retry is left
	// to the one waiting.
	Cleared bool
	Next    string
}

type cardData struct {
	App, ID     string
	Chip, Color string
	Source      string
	Author      string // blank when it duplicates Source
	Age         string
	Title       string // blank when x carries the full text as both title and body
	ListTitle   string
	PreviewBody template.HTML
	FullBody    template.HTML
	URL         string
	Link        string // this item's own page here, blank when that page is what you are on
	Video       string // mp4 for the inline player: the app's own, or this server's bilibili route
	Keep        string // where the footer's keep link saves that mp4 from
	// The douban app's link to the same post: template.URL so douban:// survives escaping.
	AppURL template.URL
	// The server-side keep (see keep.go): what the download server is handed, the file it
	// writes, and how that has gone. KeepServer is the page having one at all.
	KeepSrc, KeepName    string
	KeepTitle            string // the post's text, for a file name when the video has no title
	KeepState, KeepError string
	KeepServer           bool
	Poster               string
	VidLen               string // "1:23" badge over the poster; blank when the length is unknown
	HasVideo             bool   // this card or its quote has a player, so show the shared controls
	Audio                string // attached episode file; the card shows an inline audio player
	RedGif               string // redgifs clip id; the footer offers to fetch and play it
	YouTube              string // YouTube video this item is about; the page grows a player for it
	Type                 string // what the card carries: "video", "short", "audio" or "text"
	Images               []string
	HasImage             bool // this card or its quote has stills, so offer the image toggle
	Quote                *quoteData
	// A Hacker News or reddit card: the footer offers a briefing of the
	// discussion under it, which is the half of the item the feed does not carry.
	Gist   bool
	Expand bool
	Saved  bool    // starred: the footer button offers to unsave it
	Pos    float64 // seconds into PosSrc to resume at; 0 when there is nothing to resume
	PosSrc string  // the stream that position belongs to
	// A blocked row: the title and where it came from, without the content that
	// is the part you asked not to see, and the keyword that caught it.
	Compact bool
	Keyword string
	// Already read: the deck's history tail. The card is rendered marked so
	// walking back onto it and forward again is the ordinary unread/read pair,
	// and flagged so the chip counts leave it alone (it left them when it was
	// first read).
	Read bool
	// In the skipped view, what the model gave this item, as "0.08". The card
	// wears it so a judgment can be argued with rather than just obeyed. Rank is
	// the rung it landed on and Gisted whether its discussion is read and
	// waiting, which the chips count when nothing else counted them for this
	// page.
	Worth string
	Rank  int
	// The rung's key ("click"), which is what its chip is keyed by: the card
	// wears it so reading the item takes it off that chip's count the way it
	// comes off the source's.
	RankKey    string
	Gisted     bool
	Matched    bool
	MatchedFor string
	// From a pinned source, and set aside by the sift: which chips reading this
	// card comes off.
	Pinned  bool
	Skipped bool

	ShowActions bool
}

// cardImages prepares an app's stills for the card, sending the ones the
// browser cannot fetch itself through this server instead.
func cardImages(urls []string) []string {
	out := make([]string, 0, len(urls))
	for _, u := range urls {
		out = append(out, proxied(u))
	}
	return out
}

// proxied routes a picture via /img, or a clip via /clip, when its host will not
// serve the page directly. Such a host wants a Referer naming a page of its own
// service, which no page here can produce, so the server fetches those on the
// browser's behalf. Everything else is loaded straight from its source.
func proxied(u string) string {
	at, err := url.Parse(u)
	switch {
	case err != nil || at.Scheme != "https":
		return u
	case imageReferer(at.Host) != "":
		return "/img?u=" + url.QueryEscape(u)
	case strings.HasSuffix(at.Host, clipHost):
		return clipPath + "?u=" + url.QueryEscape(u)
	}
	return u
}

// quoteData is the embedded post drawn inside a card: x's quote box.
type quoteData struct {
	KeepSrc     string
	Keep        string
	Source      string
	Author      string // blank when it duplicates Source
	PreviewBody template.HTML
	FullBody    template.HTML
	URL         string
	Video       string
	Poster      string
	VidLen      string
	Images      []string
	KeepName    string
	KeepTitle   string
	KeepState   string
	KeepError   string
	KeepServer  bool
}

// buildPageData shapes the items into what page.tmpl renders: header counts,
// per-service health dots, and one card per item.
func buildPageData(in pageInput) pageData {
	bad := map[string]bool{}
	for _, f := range in.failed {
		bad[f] = true
	}

	// The saved and blocked lists are for looking back over, not triage: no deck
	// on either, whatever the server was started with.
	swipe := in.swipe && !in.savedView && !in.blockedView && !in.itemView && in.search == nil
	cl := listClips
	if swipe {
		cl = swipeClips
	}
	var keptNow map[string]keepStatus
	if keeps != nil {
		keptNow = keeps.states()
	}
	build := func(it core.Item) cardData {
		if in.blockedView {
			return buildBlockedCard(it, in.block.caughtBy(it.App, it.ID))
		}
		if in.savedView && in.savedCompact {
			card := buildSavedCompactCard(it, cl)
			keepStates(&card, keptNow)
			return card
		}
		// In the saved view every card is saved by definition; in the feed ask
		// the store.
		starred := in.savedView || (in.saved != nil && in.saved.has(it.App, it.ID))
		card := buildCard(it, starred, cl)
		keepStates(&card, keptNow)
		// A card in a list carries the way to its own page; the item view is that
		// page, so there it would only link back to itself.
		if !in.itemView {
			card.Link = itemHref(it.App, it.ID)
		}
		// Where the item was left off, kept with the item itself. The feed shows
		// it too: a card starred earlier resumes wherever you got to in it.
		if in.saved != nil {
			card.Pos, card.PosSrc = in.saved.pos(it.App, it.ID)
		}
		// The number, wherever it is the reason the card is where it is: in the
		// skipped pile, and in the best-first order it put the page in.
		if in.skippedView || in.order == orderBest {
			card.Worth = fmt.Sprintf("%.2f", itemWorth(it, in.worth))
		}
		card.Rank, card.Gisted, card.Matched = it.Rank, it.Gisted, it.Matched
		card.Pinned, card.Skipped = pinnedBy(in.pins, it.App, it.Source), it.Skipped
		if l, ok := siftLevelOf(it.Rank); ok {
			card.RankKey = l.Key
		}
		// Which of your subjects caught it, on the card in the pick that is of
		// them: a match you cannot ask "why is this here" of is a match you end
		// up ignoring.
		if in.sel.Kind == "mine" {
			card.MatchedFor = it.MatchedFor
		}
		return card
	}
	cards := make([]cardData, 0, len(in.items))
	for _, it := range in.items {
		cards = append(cards, build(it))
	}

	savedCount := 0
	if in.saved != nil {
		savedCount = in.saved.count()
	}
	keywordText := ""
	if in.blockedView {
		keywordText = in.block.keywordText()
	}

	// A pick is a page load of one chip's items, so the counts have to come from
	// before the narrowing — hence the caller's tally, and the cards only when
	// nothing narrowed them. On the feed the source chips are also the
	// per-service status, so they are drawn for every logged-in app whether or
	// not it has anything on this page.
	tally := tallyCards(cards)
	if in.tally != nil {
		tally = *in.tally
	}
	filters := chipRow(tally, in.apps, in.pins, bad, in.sel, in.query)
	pileView := in.savedView || in.skippedView || in.blockedView || in.search != nil
	// The whole feed's chip carries the "+" the header used to: with a service's
	// backlog deeper than the sweep reached, even that number is short.
	// On a pile's page it is still the feed, not all of the pile: that is the
	// pile's own chip (pileHref).
	for i := range filters {
		for j := range filters[i].Chips {
			c := &filters[i].Chips[j]
			if pileView && c.Kind == "pinned" {
				c.Href, c.On = "/?pinned=1", false
			}
			if c.Kind != allApp {
				continue
			}
			if pileView {
				c.Count, c.Href, c.On, c.Summarize = in.feedUnread, "/", false, false
			} else {
				c.Capped = in.capped
			}
		}
	}
	// The pile's chip, while a pick inside the pile is on, is the whole pile
	// again; otherwise it is the way out to the feed.
	pileHref := "/"
	if pileView && in.sel.on() {
		pileHref = chipHref(in.query, feedSel{})
	}
	var pinnedSubs []pin
	if len(in.apps) > 0 {
		pinnedSubs = in.pins
	}
	subs := subChips(tally, in.streams, pinnedSubs, in.sel, in.query)
	emptySubs := 0
	for _, c := range subs {
		if c.Empty {
			emptySubs++
		}
	}
	// The saved and blocked lists have no pinned chip to gather anything under.
	selPin, canPin := pinOf(in.sel)
	canPin = canPin && len(in.apps) > 0
	comSub, canComments := commentSub(in.sel)
	canComments = canComments && len(in.apps) > 0

	// Only on the feed, and only where the cards on the page are the ones a
	// briefing would be of: a source pick, or no pick at all, which is the whole
	// feed and the whole backlog. in.apps is what tells the feed from the saved
	// and blocked lists and a single item's page — only the feed is given the
	// logged-in services.
	summaryApp := ""
	switch {
	case len(in.apps) == 0:
	// The skipped pile is not the backlog a briefing reads, and a briefing of it
	// would be a summary of what you have already been told to skip.
	case in.skippedView:
	// ...and the summary chip's page is already a briefing.
	case in.digestView:
	case in.sel.Kind == "app":
		summaryApp = in.sel.Key
	case !in.sel.on():
		summaryApp = allApp
	}

	updated := ""
	if !in.updated.IsZero() {
		updated = humanAgo(in.updated)
	}

	// The saved and blocked lists are ordered by when you saved or blocked
	// something, which is the only order they are any use in, so the toggle is
	// left off those views rather than drawn there doing nothing.
	// Same two views the deck itself is kept off, plus the empty one: a layout
	// toggle over nothing to lay out would be a control that does nothing.
	flip := ""
	deck := ""
	savedMode := ""
	if !in.savedView && !in.blockedView && len(in.apps) > 0 {
		flip = orderHref(in.query, in.order)
		deck = deckHref(in.query, swipe)
	} else if in.savedView && len(in.items) > 0 {
		savedMode = savedModeHref(in.query, in.savedCompact)
	}
	tags := in.tags
	if tags == nil {
		tags = map[string][]string{}
	}
	tagSelected := false
	for _, chip := range in.tagFilters {
		if chip.On {
			tagSelected = true
			break
		}
	}

	var picked []filterChip
	switch {
	case in.savedView:
		picked = append(picked, filterChip{Label: "saved"})
	case in.skippedView:
		picked = append(picked, filterChip{Label: "skipped"})
	case in.blockedView:
		picked = append(picked, filterChip{Label: "blocked"})
	case in.search != nil:
		picked = append(picked, filterChip{Label: "search"})
	}
	for _, g := range filters {
		for _, c := range g.Chips {
			if c.On {
				picked = append(picked, c)
			}
		}
	}
	for _, c := range append(append([]filterChip{}, subs...), in.tagFilters...) {
		if c.On {
			picked = append(picked, c)
		}
	}

	head := "all — tui"
	if in.itemView && len(in.items) > 0 {
		head = headTitle(in.items[0])
	}
	scope := parseSearchScope(nil)
	if in.search != nil {
		head, scope = in.search.Query, in.search.Scope
	}

	// The history tail goes in front of the cards, after everything that counts
	// them: these items are read, they are off the header and the chips already,
	// and a page that counted them again would report the backlog twice.
	// The list has no back arrow, so there the gist pile's read ones go after
	// the unread, the one read last first.
	deckStart := 0
	behind := make([]cardData, 0, len(in.behind))
	for _, it := range in.behind {
		card := build(it)
		card.Read = true
		behind = append(behind, card)
	}
	if swipe {
		deckStart = len(behind)
		// A gist pile read through opens on the one read last rather than on the
		// deck's end note: going back to them is all its page is for now.
		if in.sel.Kind == "gist" && len(cards) == 0 && deckStart > 0 {
			deckStart--
		}
		cards = append(behind, cards...)
	} else {
		slices.Reverse(behind)
		cards = append(cards, behind...)
	}

	return pageData{
		HeadTitle:     head,
		Unread:        tally.unread(),
		Total:         in.total,
		More:          in.total > len(in.items),
		Capped:        in.capped,
		Updated:       updated,
		Fetching:      in.fetching,
		Saved:         savedCount,
		SavedView:     in.savedView,
		SavedCompact:  in.savedCompact,
		SavedModeHref: savedMode,
		TagSelected:   tagSelected,
		Blocked:       in.block.count(),
		BlockedView:   in.blockedView,
		SkippedView:   in.skippedView,
		Skipped:       in.skipped,
		Search:        in.search,
		Scope:         scope,
		ItemView:      in.itemView,
		ClearBlocked:  in.blockedView && in.block.count() > 0,
		Keywords:      in.block.keywordCount(),
		KeywordText:   keywordText,
		Interests:     in.interests,
		Filters:       filters,
		PileHref:      pileHref,
		Subs:          subs,
		EmptySubs:     emptySubs,
		SubsShown:     len(subs) > emptySubs,
		CanPin:        canPin,
		Pinned:        canPin && slices.Contains(in.pins, selPin),
		CanComments:   canComments,
		Comments:      canComments && slices.Contains(in.commentSubs, comSub),
		Picked:        picked,
		Quick:         quickRow(filters),
		Sel:           in.sel.String(),
		SummaryApp:    summaryApp,
		SummaryOpen:   summaryApp != "" && in.summaryOpen,
		DigestView:    in.digestView,
		Digest:        in.digest,
		DigestRunning: in.digestRunning,
		DigestPrev:    in.digestPrev,
		SumLang:       in.sumLang,
		Asc:           in.order != orderDesc,
		SortWord:      sortWord(in.order),
		SortMark:      sortMark(in.order),
		SortTitle:     sortTitle(in.order),
		SortHref:      flip,
		Swipe:         swipe,
		DeckStart:     deckStart,
		// Not on the summary chip's page: what clears a digest is its own next
		// button, which clears exactly the batch it read.
		BulkMark:    !in.savedView && !in.blockedView && !in.itemView && !in.digestView && in.search == nil,
		DeckHref:    deck,
		Warn:        in.warn,
		StaleLogins: in.staleLogins,
		Logins:      signinApps(),
		HasApps:     len(in.apps) > 0,
		Cards:       cards,
		TagFilters:  in.tagFilters,
		SavedTags:   tags,
		TagOptions:  savedTagOptions,
	}
}

// headTitle names one item for the tab and for whatever renders a link to it:
// its own title, or the first line of a post that has none (x), clipped. An
// item with neither falls back to the source it came from, so the URL still
// says something about where it goes.
func headTitle(it core.Item) string {
	s := strings.TrimSpace(itemTitle(it))
	if s == "" {
		s = strings.TrimSpace(it.Body)
	}
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if s == "" {
		s = strings.TrimSpace(it.Source)
	}
	if r := []rune(s); len(r) > 70 {
		s = strings.TrimSpace(string(r[:70])) + "…"
	}
	if s == "" {
		return "item — tui"
	}
	return s + " — tui"
}

// itemHref is one item's own page: the URL to send somebody, or to keep for an
// item worth coming back to on its own rather than through the list it happened
// to be in. app+id names an item everywhere else here (the save, tag and mark
// endpoints all take exactly that pair), so the link is that pair in a query
// rather than a path — an id is the service's own string and may carry slashes.
func itemHref(app, id string) string {
	if app == "" || id == "" {
		return ""
	}
	return "/item?" + url.Values{"app": {app}, "id": {id}}.Encode()
}

func filterSavedByTag(items []core.Item, tags map[string][]string, tag string) []core.Item {
	if tag == "" {
		return items
	}
	out := make([]core.Item, 0, len(items))
	for _, item := range items {
		assigned := tags[item.Key()]
		if tag == "untagged" {
			if len(assigned) == 0 {
				out = append(out, item)
			}
			continue
		}
		if itemHasTag(tags, item.Key(), tag) {
			out = append(out, item)
		}
	}
	return out
}

func savedTagFilters(items []core.Item, tags map[string][]string, current string, q url.Values) []filterChip {
	counts := map[string]int{}
	for _, item := range items {
		assigned := tags[item.Key()]
		if len(assigned) == 0 {
			counts["untagged"]++
		}
		for _, tag := range assigned {
			if validSavedTag(tag) {
				counts[tag]++
			}
		}
	}
	options := append([]string{"untagged"}, savedTagOptions...)
	out := make([]filterChip, 0, len(options))
	for _, tag := range options {
		on := current == tag
		out = append(out, filterChip{
			Kind: "tag", Key: tag, Label: tag, Count: counts[tag], On: on,
			Href: tagHref(q, tag, on), Hidden: counts[tag] == 0 && !on,
		})
	}
	return out
}

func tagHref(q url.Values, tag string, on bool) string {
	out := url.Values{}
	for key, values := range q {
		if key != "tag" && key != "json" {
			out[key] = values
		}
	}
	if !on {
		out.Set("tag", tag)
	}
	return "/?" + out.Encode()
}

// appLabel and appColor are how a service shows up on a card: its short chip
// name and the theme color the terminal gives it, with a fallback for an app
// the web view hasn't been taught yet.
func appLabel(app string) string {
	if l := appLabels[app]; l != "" {
		return l
	}
	if p, ok := customs.lookup(app); ok && p.meta.Label != "" {
		return p.meta.Label
	}
	return app
}

func appColor(app string) string {
	if c := appColors[app]; c != "" {
		return c
	}
	if p, ok := customs.lookup(app); ok {
		if p.meta.Color != "" {
			return p.meta.Color
		}
		return customColor
	}
	return "#4a9eff"
}

// itemTitle is the title a card shows: blank for a post that carries its whole
// text as both title and body (x), which has no headline of its own to draw
// above the text. It is also what the block list reads — one rule for what
// counts as a title, so the words match what you can see.
func itemTitle(it core.Item) string {
	title := strings.TrimSpace(it.Title)
	if body := strings.TrimSpace(it.Body); body != "" && body == title {
		return ""
	}
	return title
}

// buildBlockedCard is the compact row the blocked list renders: where it came
// from, its title, and the keyword that caught it. No body, no player, no
// stills — that is the part you asked not to see, and leaving it out is what
// keeps a long list scannable.
func buildBlockedCard(it core.Item, why string) cardData {
	author := it.Author
	if author == it.Source {
		author = ""
	}
	return cardData{
		App:     it.App,
		ID:      it.ID,
		Chip:    appLabel(it.App),
		Color:   appColor(it.App),
		Source:  it.Source,
		Author:  author,
		Age:     it.Age,
		Title:   itemTitle(it),
		URL:     originalPostURL(it),
		Type:    itemType(it),
		Keyword: why,
		Compact: true,
	}
}

// keepStates marks a card, and its quote, with how their keeps stand. Nil
// states is a server with no keeper, whose cards keep the /dl link.
func keepStates(c *cardData, states map[string]keepStatus) {
	if states == nil {
		return
	}
	if c.KeepName != "" {
		st := states[c.KeepName]
		c.KeepServer, c.KeepState, c.KeepError = true, st.State, st.Error
	}
	if q := c.Quote; q != nil && q.KeepName != "" {
		st := states[q.KeepName]
		q.KeepServer, q.KeepState, q.KeepError = true, st.State, st.Error
	}
}

func buildSavedCompactCard(it core.Item, cl clips) cardData {
	card := buildCard(it, true, cl)
	card.Compact = true
	card.ListTitle = strings.TrimSpace(it.Title)
	if card.ListTitle == "" {
		card.ListTitle = strings.TrimSpace(it.Body)
	}
	return card
}

func buildCard(it core.Item, starred bool, cl clips) cardData {
	chip, color := appLabel(it.App), appColor(it.App)

	title := itemTitle(it)
	body := strings.TrimSpace(it.Body)
	author := it.Author
	if author == it.Source {
		author = ""
	}

	c := cardData{
		App:    it.App,
		ID:     it.ID,
		Chip:   chip,
		Color:  color,
		Source: it.Source,
		Author: author,
		Age:    it.Age,
		Title:  title,
		URL:    originalPostURL(it),
		AppURL: doubanAppURL(it.App, it.URL),
		Video:  proxied(it.Video),
		Poster: proxied(it.Poster),
		VidLen: vidLen(it.VidSecs),
		Audio:  it.Audio,
		Images: cardImages(it.Images),
		Saved:  starred,
	}
	c.ShowActions = true
	// Two content panels: a clipped preview and a full version the footer's
	// expand toggle reveals. linkify escapes, so the HTML is safe as-is.
	if body != "" {
		c.PreviewBody = template.HTML(preview(body, cl.body))
		c.FullBody = template.HTML(linkify(body))
	}
	if it.Quote != nil {
		c.Quote = buildQuote(*it.Quote, cl.quote)
	}
	if c.Video == "" {
		// A bilibili post links a watch page and nothing else: the stream behind it
		// is resolved and proxied by /bili, so the player points there. Everything
		// else that hides a clip behind a link is redgifs.
		if bv := biliVideoID(it.App, it.URL); bv != "" {
			c.Video = biliPath + "?id=" + bv
		} else {
			c.RedGif = redgifID(it.URL, it.Title, it.Body)
		}
	}
	c.YouTube = ytLinkID(it)
	c.Keep = keepURL(it.App, it.ID, c.Video)
	c.KeepSrc = keepSource(it, c.Video, c.YouTube, c.RedGif)
	if c.KeepSrc != "" {
		c.KeepName = keepName(it.App + "-" + it.ID)
		c.KeepTitle = keepTitle(it.Title, it.Body)
	}
	if c.Quote != nil && c.Quote.Video != "" && it.Quote != nil {
		c.Quote.Keep = keepURL(it.App, it.ID+"-quote", c.Quote.Video)
		c.Quote.KeepSrc = c.Quote.Video
		if strings.HasPrefix(c.Quote.Video, clipPath+"?") {
			c.Quote.KeepSrc = it.Quote.URL
		}
		c.Quote.KeepName = keepName(it.App + "-" + it.ID + "-quote")
		c.Quote.KeepTitle = keepTitle(it.Quote.Text, it.Title, it.Body)
	}
	c.HasVideo = c.Video != "" || (c.Quote != nil && c.Quote.Video != "")
	c.HasImage = len(c.Images) > 0 || (c.Quote != nil && len(c.Quote.Images) > 0)
	_, c.Gist = gistRefOf(it)
	c.Expand = needsExpand(body, title, cl.body) || (c.Quote != nil && c.Quote.PreviewBody != c.Quote.FullBody)
	c.Type = itemType(it)
	return c
}

func originalPostURL(it core.Item) string {
	if it.App == "reddit" && it.ID != "" && !strings.HasPrefix(it.ID, commentPrefix) {
		return "https://old.reddit.com/comments/" + url.PathEscape(it.ID) + "/"
	}
	return it.URL
}

// doubanAppPaths turn a douban web URL into the douban:// link the app opens,
// as m.douban.com/to_app maps them. A shape not listed gets no app button.
var doubanAppPaths = []struct {
	re  *regexp.Regexp
	app string
}{
	{regexp.MustCompile(`^https?://www\.douban\.com/people/[^/]+/status/(\d+)`), "status/"},
	{regexp.MustCompile(`^https?://www\.douban\.com/topic/(\d+)`), "topic/"},
	{regexp.MustCompile(`^https?://www\.douban\.com/group/topic/(\d+)`), "group/topic/"},
	{regexp.MustCompile(`^https?://www\.douban\.com/photos/photo/(\d+)`), "photo/"},
	{regexp.MustCompile(`^https?://www\.douban\.com/podcast_episode/(\d+)`), "podcast/episode/"},
	{regexp.MustCompile(`^https?://www\.douban\.com/note/(\d+)`), "note/"},
	{regexp.MustCompile(`^https?://(?:movie|book|music)\.douban\.com/review/(\d+)`), "review/"},
	{regexp.MustCompile(`^https?://movie\.douban\.com/subject/(\d+)`), "movie/"},
	{regexp.MustCompile(`^https?://book\.douban\.com/subject/(\d+)`), "book/"},
	{regexp.MustCompile(`^https?://music\.douban\.com/subject/(\d+)`), "music/"},
}

func doubanAppURL(app, rawURL string) template.URL {
	if app != "douban" {
		return ""
	}
	for _, p := range doubanAppPaths {
		if m := p.re.FindStringSubmatch(rawURL); m != nil {
			return template.URL("douban://douban.com/" + p.app + m[1])
		}
	}
	return ""
}

// biliVideoRe matches the bvid in a bilibili watch URL. A series episode
// (/bangumi/play/ep…) has no bvid and so no stream this server can resolve; those
// cards stay a link out.
var biliVideoRe = regexp.MustCompile(`bilibili\.com/video/(BV[0-9A-Za-z]{10})`)

// biliVideoID is the bilibili video a card is about, blank when the item is not
// a bilibili post or does not name one.
func biliVideoID(app, rawURL string) string {
	if app != "bilibili" {
		return ""
	}
	if m := biliVideoRe.FindStringSubmatch(rawURL); m != nil {
		return m[1]
	}
	return ""
}

// keepURL is where the footer's keep link saves the card's clip from: a direct
// mp4 goes through /dl, which names the file and gets around the CDN turning away
// a cross-origin download, while a bilibili clip is already coming through this
// server and only needs to be asked for as an attachment.
func keepURL(app, id, video string) string {
	switch {
	case video == "":
		return ""
	case strings.HasPrefix(video, biliPath+"?"), strings.HasPrefix(video, clipPath+"?"):
		return video + "&dl=1"
	default:
		return "/dl?n=" + app + "-" + id + ".mp4&u=" + url.QueryEscape(video)
	}
}

// ytLinkRe is the client's ytId() as a test: a card linking a YouTube video
// grows a player in the browser, so the saved list should call it a video even
// though nothing was attached to the item.
var ytLinkRe = regexp.MustCompile(`(?:youtube\.com/watch\?[^#]*v=|youtu\.be/|youtube\.com/shorts/|youtube\.com/embed/)([\w-]{11})`)

// ytLinkID is the first YouTube video an item names, blank when it names none.
// The browser grows a player from the links it can see in the card, and a link
// post carries its link nowhere the card draws it — a reddit post to YouTube
// reads as a title and a thumbnail, and its open link goes to the comments —
// so the id is picked out here and handed to the page.
func ytLinkID(it core.Item) string {
	m := ytLinkRe.FindStringSubmatch(it.URL + " " + it.Title + " " + it.Body)
	if m == nil {
		return ""
	}
	return m[1]
}

// videoFloor separates a video from a short: at or over it, the item is
// something to sit down and watch; under it, it is one of the loops a timeline
// attaches to a sentence. Both get a chip of their own — a short is still
// something to watch, it just isn't what the video chip is for — and the length
// stays the badge over the player either way.
const videoFloor = 5 * 60

// itemType sorts an item by what it carries, so a list can be sliced into
// things to watch, things to listen to, and things to read. Read off the item
// rather than the built card, because the feed picks a type before it has built
// anything. An item with both a player and an episode is audio, however long
// the clip: the episode is what you would sit down for, and a clip attached to
// it is not the point.
func itemType(it core.Item) string {
	switch {
	case it.Audio != "":
		return "audio"
	case carriesVideo(it) && !shortClip(it):
		return "video"
	case carriesVideo(it):
		return "short"
	default:
		return "text"
	}
}

func carriesVideo(it core.Item) bool {
	quoteVid := it.Quote != nil && it.Quote.Video != ""
	switch {
	case it.Video != "", quoteVid,
		biliVideoID(it.App, it.URL) != "",
		redgifID(it.URL, it.Title, it.Body) != "",
		ytLinkRe.MatchString(it.URL + " " + it.Title + " " + it.Body):
		return true
	}
	return false
}

// shortClip reports whether the longest clip an item is known to carry runs
// under videoFloor. A length of zero is the app reporting none, not a clip of no
// length: an unknown length stays a video, since not knowing how long something
// runs is not knowing that it is short. That is where a linked YouTube clip
// lands — its length is looked up from the browser, over /ytlen, long after this
// — and a redgifs clip, which is not resolved until you ask for it. The
// exception is an x GIF: x states no length for one, but it is always a loop of
// a few seconds.
func shortClip(it core.Item) bool {
	secs := it.VidSecs
	if it.Quote != nil && it.Quote.VidSecs > secs {
		secs = it.Quote.VidSecs
	}
	if secs == 0 {
		vid := it.Video
		if vid == "" && it.Quote != nil {
			vid = it.Quote.Video
		}
		return strings.HasPrefix(vid, xGIFPrefix)
	}
	return secs < videoFloor
}

// xGIFPrefix is where x serves an animated GIF as mp4; a real video lives
// under ext_tw_video or amplify_video.
const xGIFPrefix = "https://video.twimg.com/tweet_video/"

// chipRow builds the chip row over a list: one group per axis (which service it
// came from, what it carries), each chip counting the unread items it stands
// for, so reading takes the counts down alongside the header's. Only one chip
// can be on, and picking it loads a page of its items alone, so every count is
// what that chip would bring rather than what it would leave.
//
// apps is the logged-in services, which the feed passes and the saved list
// doesn't. Given them, every one gets a chip whether or not it has anything on
// this page, because a source chip is also that service's status light — a
// service that failed to fetch has nothing to show and is exactly the one worth
// seeing. Without them (the saved list, read off disk, no service to be up or
// down) a group that would light up the whole list narrows nothing and is left
// out, and with both left out there is no row to draw.
func chipRow(t feedTally, apps []string, pins []pin, bad map[string]bool, sel feedSel, q url.Values) []filterGroup {
	var out []filterGroup
	var appChips []filterChip
	feed := len(apps) > 0 // the live feed, as against the saved and blocked lists
	if feed {
		// Every logged-in service, plus anything the list carries from one that
		// isn't (items cached before a logout are still items to filter by).
		live := map[string]bool{}
		for _, a := range apps {
			live[a] = true
			chip := filterChip{
				Kind: "app", Key: a, Label: appLabel(a), Color: appColor(a), Count: t.apps[a],
				State: "ok", Title: appSaying(a) + ": live", Says: appSaying(a),
				// Nothing unread is nothing to brief anybody on, and the chip is
				// still drawn at zero as that service's status light.
				Summarize: t.apps[a] > 0,
			}
			if bad[a] {
				chip.State, chip.Title = "bad", appSaying(a)+": failed to load"
			}
			appChips = append(appChips, chip)
		}
		// A service logged out of still has whatever was cached before that, and a
		// backlog is a backlog whoever is still logged in.
		for a, n := range t.apps {
			if !live[a] {
				appChips = append(appChips, filterChip{
					Kind: "app", Key: a, Label: appLabel(a), Color: appColor(a), Count: n,
					Says: appSaying(a), Summarize: n > 0,
				})
			}
		}
		// A pin on a source that is gone keeps a chip, which is the way to unpin it.
		for _, p := range pins {
			if _, cached := t.apps[p.App]; !live[p.App] && !cached {
				live[p.App] = true
				appChips = append(appChips, filterChip{
					Kind: "app", Key: p.App, Label: appLabel(p.App), Color: appColor(p.App), Says: appSaying(p.App),
				})
			}
		}
		for i := range appChips {
			appChips[i].Pinned = slices.Contains(pins, pin{App: appChips[i].Key})
		}
		sortChips(appChips)
		// Among the sources because that is what it is made of, and because they
		// are the group that stays up beside a source's subcategories.
		if len(pins) > 0 {
			appChips = append([]filterChip{{
				Kind: "pinned", Key: "pinned", Label: "pinned", Count: t.pinned,
				Title: "everything unread from what you pinned, whatever the sift made of it",
			}}, appChips...)
		}
		// The whole feed, first in the row: it is the way back from a pick, and its
		// sparkle briefs every source at once — the one briefing that can say what
		// the day was about rather than what one service's day was about.
		appChips = append([]filterChip{{
			Kind: allApp, Key: allApp, Label: allApp, Count: t.unread(),
			Says: "the whole feed", Summarize: t.unread() > 0,
		}}, appChips...)
	} else if len(t.apps) > 1 {
		for a, n := range t.apps {
			appChips = append(appChips, filterChip{
				Kind: "app", Key: a, Label: appLabel(a), Color: appColor(a), Count: n,
				Says: appSaying(a),
			})
		}
		sortChips(appChips)
		// The saved and blocked lists narrow by source too, and the way back from
		// one is the same chip. Nothing to brief there: neither list is a backlog.
		appChips = append([]filterChip{{
			Kind: allApp, Key: allApp, Label: allApp, Count: t.unread(),
		}}, appChips...)
	}
	if len(appChips) > 0 {
		out = append(out, filterGroup{Chips: appChips, Sources: true})
	}

	// The ladder, after the sources and before the content types: what a sift
	// made of the backlog, as three chips you can stand in. Drawn highest first
	// — "must read" is the one you came for — and only where a run has actually
	// judged something, since a row of three zeroes is a row of nothing.
	if len(t.ranks) > 0 {
		var g filterGroup
		for rank := len(siftLevels); rank >= 1; rank-- {
			n := t.ranks[rank]
			l, ok := siftLevelOf(rank)
			if !ok || n == 0 {
				continue
			}
			g.Chips = append(g.Chips, filterChip{Kind: "rank", Key: l.Key, Label: l.Label, Count: n})
		}
		if len(g.Chips) > 0 {
			out = append(out, g)
		}
	}

	// What the reader asked for by name, first of the three loose chips: a list
	// they typed themselves outranks anything a model worked out about them, so
	// it sits closest to the sources and its items are never skipped.
	if t.matched > 0 {
		out = append(out, filterGroup{Chips: []filterChip{{
			Kind: "mine", Key: "mine", Label: "for me", Count: t.matched,
		}}})
	}

	// The discussions already read, as one chip of their own at the end of the
	// row. A gist is a minute of waiting, so you fire off a handful from the
	// cards and carry on; this is where they turn up when they are done, to be
	// read one after another like any other page of the feed.
	// Drawn empty rather than left out, and hidden until it holds something: the
	// chip has to be able to appear the moment you tap gist on a card, and a page
	// that only grew the chip on its next load is a page where asking for a
	// discussion looks like it did nothing.
	// ...and beside it the digests a fetch wrote without being asked: one chip
	// for the pile, counting what is still waiting to be read. Hidden while it
	// holds nothing, for the reason the gist chip is: it has to be able to
	// appear on a page that was loaded before the run finished.
	if feed {
		out = append(out, filterGroup{Pile: true, Chips: []filterChip{{
			Kind: "gist", Key: "gist", Label: "gist", Count: t.gists, Of: t.gistsKept, Hidden: t.gists == 0 && t.gistsKept == 0,
		}, {
			Kind: "digest", Key: "digest", Label: "summary", Count: t.digests, Hidden: t.digests == 0,
		}}})
	}

	if len(t.types) > 1 {
		var g filterGroup
		for _, ty := range []string{"text", "video", "short", "audio"} { // always this order, whatever the counts
			if n := t.types[ty]; n > 0 {
				g.Chips = append(g.Chips, filterChip{Kind: "type", Key: ty, Label: ty, Count: n})
			}
		}
		out = append(out, g)
	}

	for i := range out {
		for j := range out[i].Chips {
			c := &out[i].Chips[j]
			// The whole feed is not a pick but the absence of one, so it is on
			// exactly when nothing else is, and it goes where a cleared pick went.
			if c.Kind == allApp {
				c.On = !sel.on()
				c.Href = chipHref(q, feedSel{})
				continue
			}
			c.On = sel.Kind == c.Kind && sel.Key == c.Key
			c.Href = chipHref(q, feedSel{Kind: c.Kind, Key: c.Key})
			// Tapping the chip that is on puts the whole list back.
			if c.On {
				c.Href = chipHref(q, feedSel{})
			}
		}
	}
	return out
}

// subApps are the services whose items arrive already sorted into streams worth
// picking between: reddit's subreddits, inoreader's feeds, x's accounts (a
// following list is short enough that one chip per account is a row, not a
// backlog). Everywhere else the source name is a single site, and there is
// nothing for a second row to narrow.
var subApps = map[string]bool{"reddit": true, "inoreader": true, "x": true}

// repostMark leads an x source when the post reached the timeline as someone
// else's repost. The chip is per account, so it is dropped from the key: a
// handle's own posts and its reposted ones are the one stream.
const repostMark = "🔁 "

// subKey is what a second-row chip groups by, which is the source name except on
// x, where the name carries the repost mark and the handle is the account.
func subKey(app, source string) string {
	if app == "x" {
		return strings.TrimPrefix(source, repostMark)
	}
	return source
}

// subLabel is what that chip says. A subreddit or feed name is its own label,
// but a handle is not who you followed: x's chips wear the display name, and
// fall back to the handle for a post that arrived without one.
func subLabel(app, source, author string) string {
	if app == "x" && author != "" {
		return author
	}
	return subKey(app, source)
}

// subChips is the second row: with a source chip on, its own subcategories,
// busiest first so the ones worth a tap come first. Counted over the whole
// backlog like every other chip, so the numbers hold still whether or not one
// of them is already picked.
//
// Nothing to draw unless a source that has them is the chip that is on, and
// nothing to draw for a single subcategory either: picking the only one there
// is narrows nothing.
//
// A pinned subcategory keeps its chip with nothing in the feed: that chip is the
// way to unpin it, and all it brought may be in the skipped pile. The rest of
// known with nothing in the feed are marked empty, for the dialog to keep back
// until asked.
func subChips(t feedTally, known map[string]string, pins []pin, sel feedSel, q url.Values) []filterChip {
	if sel.Kind != "app" || !subApps[sel.Key] {
		return nil
	}
	subs := maps.Clone(t.subs[sel.Key])
	if subs == nil {
		subs = map[string]subCount{}
	}
	for key, label := range known {
		if _, ok := subs[key]; !ok {
			subs[key] = subCount{label: label}
		}
	}
	kept := false
	for _, p := range pins {
		if p.App != sel.Key || p.Sub == "" {
			continue
		}
		kept = true
		if _, ok := subs[p.Sub]; !ok {
			subs[p.Sub] = subCount{}
		}
	}
	if len(subs) < 2 && !kept {
		return nil
	}
	out := make([]filterChip, 0, len(subs))
	for key, s := range subs {
		label := s.label
		if label == "" {
			label = key
		}
		out = append(out, filterChip{Kind: "sub", Key: key, Label: label, Count: s.n, Title: key,
			Pinned: slices.Contains(pins, pin{App: sel.Key, Sub: key})})
	}
	sortChips(out)
	for i := range out {
		c := &out[i]
		c.On = sel.Sub == c.Key
		next := feedSel{Kind: sel.Kind, Key: sel.Key, Sub: c.Key}
		if c.On {
			next.Sub = "" // tapping the one that is on hands the whole source back
		}
		c.Empty = c.Count == 0 && !c.On && !c.Pinned
		c.Href = chipHref(q, next)
	}
	return out
}

// chipHref is where a chip goes: this page's query with whichever filter param
// was on swapped for the chip's own, so the sort order (and the saved view)
// survives a pick. An empty sel is the link back to the whole list.
func chipHref(q url.Values, sel feedSel) string {
	out := url.Values{}
	for k, v := range q {
		switch k {
		// The filter params this replaces, one no page carries, the briefing flag
		// and the cleared digest prev went back to: a pick is a page of cards,
		// whatever the page it was tapped from happened to be showing.
		case "app", "type", "rank", "gist", "digest", "mine", "pinned", "x", "sub", "json", "summary", "at", "from":
		default:
			out[k] = v
		}
	}
	switch sel.Kind {
	case "app", "type", "rank":
		out.Set(sel.Kind, sel.Key)
	case "gist":
		out.Set("gist", "1")
	case "digest":
		out.Set("digest", "1")
	case "mine":
		out.Set("mine", "1")
	case "pinned":
		out.Set("pinned", "1")
	}
	if sel.Kind == "app" && sel.Sub != "" {
		out.Set("sub", sel.Sub)
	}
	// A rung is a shortlist, and a shortlist is read best first: a dozen items
	// the sift thought highly of are not a sequence to work through in the
	// order they happened. The toggle can still turn it around from there.
	if sel.Kind == "rank" {
		out.Set("order", orderBest)
	}
	if len(out) == 0 {
		return "/"
	}
	return "/?" + out.Encode()
}

// digestHref is the summary chip's page on one digest next has cleared, or on
// the one waiting when at is zero.
func digestHref(q url.Values, at int64) string {
	href := chipHref(q, feedSel{Kind: "digest", Key: "digest"})
	if at == 0 {
		return href
	}
	return href + "&at=" + strconv.FormatInt(at, 10)
}

// orderHref is where the header's sort toggle goes: this page with the order
// turned around and everything else about it (the chip that is on, the view)
// left where it was. The order it lands on is always spelled out, even when it
// is the default one, so the page it opens states which way it runs whether or
// not the browser got as far as remembering.
func orderHref(q url.Values, order string) string {
	out := url.Values{}
	for k, v := range q {
		switch k {
		// Reordering is something you ask of the cards, so it lands on them.
		case "order", "json", "summary":
		default:
			out[k] = v
		}
	}
	out.Set("order", nextOrder(order))
	return "/?" + out.Encode()
}

// The toggle is one link cycling three orders, oldest → newest → best → oldest.
// Best comes last because it is the one that needs a sift behind it to mean
// anything; the two clock orders are what the feed is without one.
func nextOrder(order string) string {
	switch order {
	case orderAsc:
		return orderDesc
	case orderDesc:
		return orderBest
	default:
		return orderAsc
	}
}

func sortWord(order string) string {
	switch order {
	case orderDesc:
		return "newest"
	case orderBest:
		return "best"
	default:
		return "oldest"
	}
}

func sortMark(order string) string {
	switch order {
	case orderDesc:
		return "↓"
	case orderBest:
		return "✦"
	default:
		return "↑"
	}
}

func sortTitle(order string) string {
	return sortWord(order) + " first — tap for " + sortWord(nextOrder(order)) + " first"
}

// deckHref is where the header's layout toggle goes: this page as the other
// layout, everything else about it left where it was. Spelled out either way,
// like the order, so the page it opens states its own layout whether or not the
// browser got as far as remembering.
func deckHref(q url.Values, deck bool) string {
	out := url.Values{}
	for k, v := range q {
		switch k {
		// Likewise the layout: it is the cards' layout being changed.
		case "deck", "json", "summary":
		default:
			out[k] = v
		}
	}
	if deck {
		out.Set("deck", "0")
	} else {
		out.Set("deck", "1")
	}
	return "/?" + out.Encode()
}

func savedModeHref(q url.Values, compact bool) string {
	out := url.Values{}
	for k, v := range q {
		switch k {
		case "compact", "json", "deck":
		default:
			out[k] = v
		}
	}
	if !compact {
		out.Set("compact", "1")
	} else {
		out.Set("compact", "0")
	}
	return "/?" + out.Encode()
}

// deckWanted reads the layout a request asks for. Which of the two a client
// wants is the client's business — one browser is a phone that wants a card at
// a time, another the desktop that wants the list — so there is no server-side
// flag for it: the page asks for ?deck=1, remembers what it asked, and asks
// again next time. A request that says nothing gets the list, which is also
// what a browser with nothing to remember starts from until the head script
// makes its one guess from the pointer it's being touched with.
func deckWanted(q url.Values) bool {
	return q.Get("deck") == "1"
}

// parseSel reads the chip a request is asking for. ?x=foryou is how For You was
// picked while it was a live fetch rather than a source of its own; it still
// lands on it, so a link kept from then still opens what it named.
func parseSel(q url.Values) feedSel {
	if q.Get("x") == "foryou" {
		return feedSel{Kind: "app", Key: xForYouApp}
	}
	// ?app=all is the whole feed, which is the absence of a pick rather than a
	// source called "all": the chip links to "/", but a URL typed or kept by hand
	// should land on the same page rather than on a source nobody has.
	if a := q.Get("app"); a != "" && a != allApp {
		sel := feedSel{Kind: "app", Key: a}
		if subApps[a] {
			sel.Sub = q.Get("sub")
		}
		return sel
	}
	switch ty := q.Get("type"); ty {
	case "text", "video", "short", "audio":
		return feedSel{Kind: "type", Key: ty}
	}
	if q.Get("gist") == "1" {
		return feedSel{Kind: "gist", Key: "gist"}
	}
	if q.Get("digest") == "1" {
		return feedSel{Kind: "digest", Key: "digest"}
	}
	if q.Get("mine") == "1" {
		return feedSel{Kind: "mine", Key: "mine"}
	}
	if q.Get("pinned") == "1" {
		return feedSel{Kind: "pinned", Key: "pinned"}
	}
	if r := q.Get("rank"); r != "" {
		for _, l := range siftLevels {
			if l.Key == r {
				return feedSel{Kind: "rank", Key: r}
			}
		}
	}
	return feedSel{}
}

// selectItems narrows a list to the picked chip.
func selectItems(items []core.Item, sel feedSel) []core.Item {
	if !sel.on() {
		return items
	}
	out := make([]core.Item, 0, len(items))
	for _, it := range items {
		switch sel.Kind {
		case "app":
			if it.App == sel.Key && (sel.Sub == "" || subKey(it.App, it.Source) == sel.Sub) {
				out = append(out, it)
			}
		case "type":
			if itemType(it) == sel.Key {
				out = append(out, it)
			}
		case "rank":
			if l, ok := siftLevelOf(it.Rank); ok && l.Key == sel.Key {
				out = append(out, it)
			}
		case "gist":
			if it.Gisted {
				out = append(out, it)
			}
		case "mine":
			if it.Matched {
				out = append(out, it)
			}
		}
	}
	return out
}

// sortChips puts the busiest first, alphabetical between ties, so the row is
// stable from load to load. It orders the subcategory row too, where the order
// is load-bearing: only the first line of it is shown, so busiest-first is what
// decides which ones you get without tapping "more".
func sortChips(chips []filterChip) {
	sort.Slice(chips, func(i, j int) bool {
		if chips[i].Count != chips[j].Count {
			return chips[i].Count > chips[j].Count
		}
		return chips[i].Key < chips[j].Key
	})
}

// buildQuote shapes an embedded post into the nested card, clipped tighter than
// the parent so a long quote can't bury the post that quotes it.
func buildQuote(q core.Quote, clip int) *quoteData {
	author := q.Author
	if author == q.Source {
		author = ""
	}
	d := &quoteData{
		Source: q.Source,
		Author: author,
		URL:    q.URL,
		Video:  proxied(q.Video),
		Poster: proxied(q.Poster),
		VidLen: vidLen(q.VidSecs),
		Images: cardImages(q.Images),
	}
	if q.Text != "" {
		d.PreviewBody = template.HTML(preview(q.Text, clip))
		d.FullBody = template.HTML(linkify(q.Text))
	}
	return d
}

// vidLen formats a clip's length for the badge over its poster ("0:42",
// "1:05:03"), so the cost of a tap is visible before anything downloads. Blank
// when the app reported no duration: no badge is better than a wrong one.
func vidLen(secs int) string {
	if secs <= 0 {
		return ""
	}
	if h := secs / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// clips is how much of a body and of a quoted post survive into the clipped
// preview panel, in runes.
type clips struct{ body, quote int }

var (
	listClips = clips{body: 220, quote: 140}
	// A swiped card owns the whole screen, so more text fits before anything
	// has to be expanded — but only about a screenful. The cap counts runes,
	// and CJK sets about twice as many lines per rune as Latin does, so it is
	// kept low enough that a dense Chinese post still leaves the footer above
	// the fold.
	swipeClips = clips{body: 420, quote: 180}
)

// needsExpand reports whether anything is clipped, i.e. there is more to reveal.
func needsExpand(body, title string, clip int) bool {
	return len([]rune(body)) > clip || len([]rune(title)) > clip
}

// preview renders the clipped panel: the first n runes, an ellipsis, and how
// many words expanding would still reveal. The count is the expand control
// itself, so the tap lands where the text stops rather than down in the
// footer. Text shorter than the clip is returned whole, which keeps preview
// and full identical for cards that need no expanding at all.
func preview(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return linkify(s)
	}
	// Half an id can still be an id, of some other film.
	head := string(r[:n])
	if at := imdbTailRe.FindStringIndex(head); at != nil && r[n] >= '0' && r[n] <= '9' {
		head = head[:at[0]]
		n = utf8.RuneCountInString(head)
	}
	return linkify(head) + `…<button class="rest" type="button" title="show the rest">` + restLabel(countWords(string(r[n:]))) + `</button>`
}

func restLabel(n int) string {
	if n == 1 {
		return "+1 word"
	}
	return fmt.Sprintf("+%d words", n)
}

// countWords counts runs of non-space text, except that each CJK rune counts
// on its own: Chinese and Japanese posts have no spaces, so a run-based count
// would report the whole remainder as one word. Stray punctuation never starts
// a word, so "你好,世界" is four and "hi, there" is two.
func countWords(s string) int {
	n, inWord := 0, false
	for _, r := range s {
		switch {
		case cjkRune(r):
			n++
			inWord = false
		case unicode.IsSpace(r):
			inWord = false
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
		default:
			if !inWord {
				n++
				inWord = true
			}
		}
	}
	return n
}

func cjkRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// redgifRe matches a redgifs watch (or embed) link. Reddit posts them as plain
// link posts, so the id in the URL is all there is to go on — the stream itself
// is resolved later, only if the footer's video button is tapped.
var redgifRe = regexp.MustCompile(`(?i)https?://(?:[\w-]+\.)?redgifs\.com/(?:watch|ifr)/([a-z0-9]{3,64})`)

// redgifID returns the first redgifs clip id among the given texts, blank when
// none of them links one.
func redgifID(texts ...string) string {
	for _, t := range texts {
		if m := redgifRe.FindStringSubmatch(t); m != nil {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

var cardMarkdown = func() goldmark.Markdown {
	md := goldmark.New(
		goldmark.WithExtensions(extension.Table, extension.Linkify),
		goldmark.WithParserOptions(parser.WithASTTransformers(util.Prioritized(imdbLinker{}, 100))),
		goldmark.WithRendererOptions(goldmarkhtml.WithHardWraps()),
	)
	md.Renderer().AddOptions(renderer.WithNodeRenderers(util.Prioritized(cardHTMLRenderer{}, 100)))
	return md
}()

// imdbRe is a title id as film posts give it: "IMDb: tt37118301".
var (
	imdbRe     = regexp.MustCompile(`tt[0-9]{7,8}`)
	imdbTailRe = regexp.MustCompile(`tt[0-9]{7}$`)
)

// imdbIDs finds the ids standing on their own in s, not ones inside a longer
// word, number or path.
func imdbIDs(s []byte) [][]int {
	joined := func(b byte) bool {
		return b == '_' || b == '-' || b == '/' || b == '=' || b >= '0' && b <= '9' || b|0x20 >= 'a' && b|0x20 <= 'z'
	}
	var out [][]int
	for _, at := range imdbRe.FindAllIndex(s, -1) {
		if (at[0] == 0 || !joined(s[at[0]-1])) && (at[1] == len(s) || !joined(s[at[1]])) {
			out = append(out, at)
		}
	}
	return out
}

// imdbLinker turns the ids in a card's text into links to their films. It works
// on the parsed text, so one that is already part of a link or code is left be.
type imdbLinker struct{}

func (imdbLinker) Transform(doc *ast.Document, reader text.Reader, _ parser.Context) {
	src := reader.Source()
	var found []*ast.Text
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch n := n.(type) {
		case *ast.Link, *ast.AutoLink, *ast.Image, *ast.CodeSpan:
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			if entering && len(imdbIDs(n.Segment.Value(src))) > 0 {
				found = append(found, n)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, n := range found {
		seg, parent, from := n.Segment, n.Parent(), n.Segment.Start
		for _, at := range imdbIDs(seg.Value(src)) {
			id := text.NewSegment(seg.Start+at[0], seg.Start+at[1])
			if id.Start > from {
				parent.InsertBefore(parent, n, ast.NewTextSegment(text.NewSegment(from, id.Start)))
			}
			link := ast.NewLink()
			link.Destination = []byte("https://www.imdb.com/title/" + string(id.Value(src)) + "/")
			link.AppendChild(link, ast.NewTextSegment(id))
			parent.InsertBefore(parent, n, link)
			from = id.Stop
		}
		// The node itself stays as the tail, since it carries the line break.
		n.Segment = text.NewSegment(from, seg.Stop)
	}
}

type cardHTMLRenderer struct{}

func (cardHTMLRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindLink, renderCardLink)
	reg.Register(ast.KindAutoLink, renderCardAutoLink)
	reg.Register(ast.KindRawHTML, renderCardRawHTML)
	reg.Register(ast.KindHTMLBlock, renderCardHTMLBlock)
	reg.Register(extensionast.KindTable, renderCardTable)
}

func renderCardLink(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		writeCardLinkStart(w, node.(*ast.Link).Destination, true)
	} else {
		_, _ = w.WriteString("</a>")
	}
	return ast.WalkContinue, nil
}

func renderCardAutoLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.AutoLink)
	destination := string(n.URL(source))
	if n.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(destination), "mailto:") {
		destination = "mailto:" + destination
	}
	writeCardLinkStart(w, []byte(destination), false)
	label := string(n.Label(source))
	if n.AutoLinkType != ast.AutoLinkEmail {
		label = linkLabel(label)
	}
	_, _ = w.Write(util.EscapeHTML([]byte(label)))
	_, _ = w.WriteString("</a>")
	return ast.WalkContinue, nil
}

func writeCardLinkStart(w util.BufWriter, destination []byte, escapeURL bool) {
	href := util.URLEscape(destination, escapeURL)
	_, _ = w.WriteString(`<a class="link" href="`)
	if !goldmarkhtml.IsDangerousURL(href) {
		_, _ = w.Write(util.EscapeHTML(href))
	}
	_, _ = w.WriteString(`" target="_blank" rel="noopener" title="`)
	_, _ = w.Write(util.EscapeHTML(destination))
	_, _ = w.WriteString(`">`)
}

func renderCardRawHTML(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.Write(util.EscapeHTML(node.(*ast.RawHTML).Text(source)))
	}
	return ast.WalkSkipChildren, nil
}

func renderCardHTMLBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	n := node.(*ast.HTMLBlock)
	if entering {
		for i := range n.Lines().Len() {
			line := n.Lines().At(i)
			_, _ = w.Write(util.EscapeHTML(line.Value(source)))
		}
	} else if n.HasClosure() {
		_, _ = w.Write(util.EscapeHTML(n.ClosureLine.Value(source)))
	}
	return ast.WalkContinue, nil
}

func renderCardTable(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString(`<div class="table-scroll"><table>`)
	} else {
		_, _ = w.WriteString("</table></div>\n")
	}
	return ast.WalkContinue, nil
}

// linkify renders safe Markdown, including GFM tables and bare links.
func linkify(s string) string {
	var b strings.Builder
	if err := cardMarkdown.Convert([]byte(s), &b); err != nil {
		return escape(s)
	}
	return b.String()
}

// linkLabel trims the scheme/www and shortens a URL for link text, keeping the
// full address in href and the title tooltip.
func linkLabel(u string) string {
	s := strings.TrimPrefix(u, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "www.")
	if r := []rune(s); len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// writeJSONItems writes the merged feed and service metadata for terminal
// clients. Saved and blocked exports pass an empty meta value.
func writeJSONItems(w io.Writer, items []core.Item, failed []string, response feedAPIResponse) {
	response.Items = make([]core.Wire, 0, len(items))
	for _, it := range items {
		wire := it.Wire()
		wire.Type = itemType(it)
		response.Items = append(response.Items, wire)
	}
	response.Failed = failed
	_ = json.NewEncoder(w).Encode(response)
}

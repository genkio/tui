package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/genkio/tui/core"
)

func postForm(path string, form url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

// One kept and one skipped item in r/japanlife, and one of each elsewhere.
func pinnedBacklog(t *testing.T, now time.Time) *feedCache {
	t.Helper()
	c := newTestCache(t)
	c.upsert([]core.Item{
		{App: "reddit", ID: "1", Source: "r/japanlife", Title: "kept"},
		{App: "reddit", ID: "2", Source: "r/japanlife", Title: "skipped"},
		{App: "reddit", ID: "3", Source: "r/golang", Title: "kept"},
		{App: "x", ID: "4", Source: "@someone", Title: "skipped"},
	}, now)
	kept, aside := siftVerdict{Worth: 0.9, Rank: 2, Interest: -1}, siftVerdict{Worth: 0.02, Rank: 1, Interest: -1}
	c.judge(map[string]siftVerdict{
		core.Key("reddit", "1"): kept, core.Key("reddit", "2"): aside,
		core.Key("reddit", "3"): kept, core.Key("x", "4"): aside,
	}, now)
	return c
}

func itemIDList(items []core.Item) string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return strings.Join(out, ",")
}

func TestPinnedHoldsWhatTheSiftSkipped(t *testing.T) {
	now := time.Now()
	c := pinnedBacklog(t, now)
	for _, tc := range []struct {
		pins []pin
		want string
	}{
		{nil, ""},
		{[]pin{{App: "reddit", Sub: "r/japanlife"}}, "1,2"},
		{[]pin{{App: "reddit"}}, "1,2,3"},
		{[]pin{{App: "reddit", Sub: "r/japanlife"}, {App: "x"}}, "1,2,4"},
	} {
		if got := itemIDList(c.pinned(now, tc.pins)); got != tc.want {
			t.Errorf("pinned by %+v = %s, want %s", tc.pins, got, tc.want)
		}
	}
	if got := itemIDList(c.unread(now, "")); got != "1,3" {
		t.Errorf("the feed = %s, want what the sift kept and no more", got)
	}

	c.setGisting("reddit", "1", now)
	c.markRead("reddit", []string{"2"}, now)
	if got := itemIDList(c.pinned(now, []pin{{App: "reddit"}})); got != "3" {
		t.Errorf("pinned = %s, want neither the read one nor the one waiting on its gist", got)
	}
}

func TestPinOnAnXAccountCatchesItsReposts(t *testing.T) {
	if !pinnedBy([]pin{{App: "x", Sub: "@someone"}}, "x", repostMark+"@someone") {
		t.Error("a repost is the same chip, so the same pin")
	}
}

func TestPinHandlerTogglesAndPersists(t *testing.T) {
	db, err := openFeedDB(filepath.Join(t.TempDir(), "feed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	pins, err := loadPinsDB(db)
	if err != nil {
		t.Fatal(err)
	}
	post := func(form url.Values) int {
		rec := httptest.NewRecorder()
		handlePin(rec, postForm("/pin", form), pins)
		return rec.Code
	}
	stored := func() []pin {
		again, err := loadPinsDB(db)
		if err != nil {
			t.Fatal(err)
		}
		return again.list()
	}

	sub := url.Values{"app": {"reddit"}, "sub": {"r/japanlife"}, "on": {"1"}}
	for range 2 {
		if code := post(sub); code != http.StatusOK {
			t.Fatalf("pin = %d", code)
		}
	}
	post(url.Values{"app": {"bakusai"}, "on": {"1"}})
	if got := stored(); len(got) != 2 || got[0] != (pin{"reddit", "r/japanlife"}) || got[1] != (pin{App: "bakusai"}) {
		t.Fatalf("stored = %+v, want each pinned once", got)
	}
	sub.Set("on", "0")
	post(sub)
	if got := stored(); len(got) != 1 || got[0].App != "bakusai" {
		t.Fatalf("stored = %+v, want only bakusai left", got)
	}
	for _, bad := range []url.Values{
		{"on": {"1"}}, {"app": {"all"}, "on": {"1"}}, {"type": {"video"}, "on": {"1"}}, {"app": {"x"}},
	} {
		if code := post(bad); code != http.StatusBadRequest {
			t.Errorf("pin %v = %d, want it refused", bad, code)
		}
	}
}

// The pick has to reach the server as itself: a pick it does not know is no pick
// at all, and clears the whole feed.
func TestMarkAllClearsOnlyThePick(t *testing.T) {
	pins := &pinStore{pins: []pin{{App: "reddit", Sub: "r/japanlife"}}}
	for _, tc := range []struct{ pick, unread, skipped string }{
		{"pinned=1", "3", "4"},
		{"rank=click", "", "2,4"},
		{"mine=1", "1,3", "2,4"},
		{"gist=1", "1,3", "2,4"},
	} {
		now := time.Now()
		c := pinnedBacklog(t, now)
		form, _ := url.ParseQuery(tc.pick)
		rec := httptest.NewRecorder()
		handleMarkAll(rec, postForm("/mark-all", form), c, newMarkFlusher(t.TempDir(), c), newSummarizer(c), pins)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.pick, rec.Code, rec.Body)
		}
		aside, _ := c.skipped(now)
		if got := itemIDList(c.unread(now, "")); got != tc.unread {
			t.Errorf("%s left %q in the feed, want %q", tc.pick, got, tc.unread)
		}
		if got := itemIDList(aside); got != tc.skipped {
			t.Errorf("%s left %q skipped, want %q", tc.pick, got, tc.skipped)
		}
	}
}

func TestPinButtonFollowsThePick(t *testing.T) {
	render := func(query string, pins ...pin) string {
		q, _ := url.ParseQuery(query)
		return renderInput(t, pageInput{
			items: []core.Item{{App: "reddit", ID: "1", Source: "r/golang", Title: "a"}},
			apps:  []string{"reddit", "x"}, now: time.Now(), query: q, sel: parseSel(q), pins: pins,
		})
	}
	japan := pin{App: "reddit", Sub: "r/japanlife"}

	none := render("")
	if !strings.Contains(none, `data-on="0" disabled`) || !strings.Contains(none, `>pin selected chip<`) {
		t.Error("with no source picked there is nothing to pin")
	}
	if strings.Contains(none, `data-kind="pinned"`) {
		t.Error("no pins, no chip")
	}
	if p := render("type=video"); !strings.Contains(p, `data-on="0" disabled`) {
		t.Error("a content type is not a thing to pin")
	}

	// Nothing of r/japanlife is in the feed, and its chip is the way to unpin it.
	source := render("app=reddit", japan)
	if !strings.Contains(source, `>pin selected chip<`) {
		t.Error("a pinned subreddit is not reddit pinned")
	}
	if !strings.Contains(source, `data-kind="sub" data-key="r/japanlife"`) {
		t.Error("a pinned subreddit keeps its chip")
	}
	if !strings.Contains(source, `href="/?pinned=1" data-kind="pinned"`) {
		t.Error("a pin brings the pinned chip")
	}
	if n := strings.Count(source, ` data-pinned="1"`); n != 1 || strings.Contains(source, `data-key="reddit" data-on="1" data-pinned`) {
		t.Errorf("only the pinned subreddit should wear the pin, got %d", n)
	}
	if p := render("", pin{App: "gone"}); !strings.Contains(p, `data-key="gone" data-on="0" data-pinned="1"`) {
		t.Error("a pin on a source that is gone still needs a chip to unpin it from")
	}
	q := url.Values{"saved": {"1"}, "app": {"reddit"}}
	if p := renderInput(t, pageInput{now: time.Now(), savedView: true, query: q, sel: parseSel(q)}); !strings.Contains(p, `data-on="0" disabled`) {
		t.Error("the saved list has no pinned chip, so nothing to pin")
	}
	if p := render("app=reddit&sub=r/japanlife", japan); !strings.Contains(p, `>unpin selected chip<`) {
		t.Error("the pinned chip should offer to be unpinned")
	}
}

func TestPinnedCardsSayWhichChipsTheyCount(t *testing.T) {
	now := time.Now()
	c := pinnedBacklog(t, now)
	pins := []pin{{App: "reddit", Sub: "r/japanlife"}}
	page := renderInput(t, pageInput{
		items: c.pinned(now, pins), apps: []string{"reddit"}, now: now, pins: pins,
		sel: feedSel{Kind: "pinned", Key: "pinned"},
	})
	if n := strings.Count(page, ` data-pinned="1"`); n != 2 {
		t.Errorf("%d cards marked pinned, want 2", n)
	}
	if n := strings.Count(page, ` data-aside="1"`); n != 1 {
		t.Errorf("%d cards marked set aside, want the skipped one", n)
	}
}

func TestEmptySubcategoriesWaitBehindTheToggle(t *testing.T) {
	now := time.Now()
	c := newTestCache(t)
	c.upsert([]core.Item{
		{App: "reddit", ID: "1", Source: "r/golang", Title: "unread"},
		{App: "reddit", ID: "2", Source: "r/quiet", Title: "read"},
		{App: "x", ID: "3", Source: "@followed", Author: "Followed", Title: "read"},
		{App: "x", ID: "4", Source: repostMark + "@stranger", Title: "read"},
	}, now)
	c.markRead("reddit", []string{"2"}, now)
	c.markRead("x", []string{"3", "4"}, now)
	if got := c.streams("x"); len(got) != 1 || got["@followed"] != "Followed" {
		t.Errorf("x streams = %v, want the followed account and no reposted stranger", got)
	}

	tally := tallyItems(c.unread(now, ""))
	render := func(query string, pins ...pin) string {
		q, _ := url.ParseQuery(query)
		sel := parseSel(q)
		return renderInput(t, pageInput{
			items: selectItems(c.unread(now, ""), sel), tally: &tally, streams: c.streams(sel.Key),
			apps: []string{"reddit", "x"}, now: now, query: q, sel: sel, pins: pins,
		})
	}
	const quiet = `<a class="fchip none" href="/?app=reddit&amp;sub=r%2Fquiet"`
	page := render("app=reddit")
	if !strings.Contains(page, quiet) || !strings.Contains(page, `>show empty chips (1)</button>`) {
		t.Error("the empty subreddit should be there to reveal")
	}
	if !strings.Contains(page, `class="filters focus" id="filters"`) {
		t.Error("a row with an unread subreddit in it takes the dialog over")
	}
	// Picked or pinned it is on show whatever the toggle says.
	if p := render("app=reddit&sub=r/quiet"); strings.Contains(p, `class="fchip none"`) || strings.Contains(p, `id="emptySubs"`) {
		t.Error("the picked chip must not be hidden")
	}
	if p := render("app=reddit", pin{App: "reddit", Sub: "r/quiet"}); strings.Contains(p, `class="fchip none"`) {
		t.Error("a pinned chip must not be hidden")
	}
}

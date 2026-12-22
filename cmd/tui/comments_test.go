package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/genkio/tui/core"
)

const quietSub = "r/quiet"

func threadPost(id string, age time.Duration) core.Item {
	return core.Item{App: "reddit", ID: id, Source: quietSub, Title: "post " + id, At: time.Now().Add(-age)}
}

func commentSweeper(t *testing.T, fetch func(core.Item) ([]core.Item, error), posts ...core.Item) (*sweeper, *feedCache) {
	t.Helper()
	c := newTestCache(t)
	c.upsert(posts, time.Now())
	s := newSweeper(t.TempDir(), c, nil, nil, false, 0)
	s.comments = &commentStore{
		state: commentState{Subs: []string{quietSub}},
		fetch: func(_ context.Context, post core.Item) ([]core.Item, error) { return fetch(post) },
	}
	return s, c
}

func TestCommentsOfAThread(t *testing.T) {
	raw := []byte(`[{"data":{"children":[{"kind":"t3","data":{"id":"abc","title":"the post"}}]}},
		{"data":{"children":[
			{"kind":"t1","data":{"id":"c1","author":"ann","body":"first &amp; best","created_utc":1766000000.0,"replies":
				{"data":{"children":[{"kind":"t1","data":{"id":"c2","author":"bob","body":"a reply","created_utc":1766000100.0,"replies":""}}]}}}},
			{"kind":"t1","data":{"id":"c3","author":"[deleted]","body":"[deleted]","replies":
				{"data":{"children":[{"kind":"t1","data":{"id":"c4","author":"cat","body":"under a deleted one","replies":""}}]}}}},
			{"kind":"t1","data":{"id":"c5","author":"AutoModerator","body":"read the rules","replies":""}},
			{"kind":"more","data":{"id":"c6"}}]}}]`)
	got, err := commentsOf(core.Item{App: "reddit", ID: "abc", Source: quietSub, Title: "the post"}, raw)
	if err != nil {
		t.Fatal(err)
	}
	if ids := itemIDList(got); ids != "t1_c1,t1_c2,t1_c4" {
		t.Fatalf("comments = %s", ids)
	}
	c := got[0]
	if c.Title != "💬 the post" || c.Body != "first & best" || c.Source != quietSub || c.Author != "ann" || c.At.Unix() != 1766000000 {
		t.Errorf("comment = %+v", c)
	}
	if link := originalPostURL(c); link != "https://old.reddit.com/comments/abc/_/c1/?context=3" {
		t.Errorf("link = %s, want the comment's own", link)
	}
	if _, ok := gistRefOf(c); ok {
		t.Error("a comment is offered a gist of a thread it does not name")
	}
}

func TestCommentSweepFilesNewOnesOnce(t *testing.T) {
	opened := map[string]int{}
	s, c := commentSweeper(t, func(p core.Item) ([]core.Item, error) {
		opened[p.ID]++
		return []core.Item{{App: "reddit", ID: "t1_" + p.ID, Source: p.Source, Title: "💬 " + p.Title, At: time.Now()}}, nil
	},
		threadPost("fresh", time.Hour), threadPost("late", 5*24*time.Hour), threadPost("old", 8*24*time.Hour),
		core.Item{App: "reddit", ID: "other", Source: "r/loud", Title: "other", At: time.Now()})
	c.markRead("reddit", []string{"late"}, time.Now())

	s.sweepComments(context.Background())
	if len(opened) != 2 || opened["fresh"] != 1 || opened["late"] != 1 {
		t.Fatalf("opened %v, want this week's threads of the picked subreddit, read or not", opened)
	}
	s.sweepComments(context.Background())
	if opened["fresh"] != 1 {
		t.Error("a thread was opened again right away")
	}

	c.markRead("reddit", []string{"t1_fresh"}, time.Now())
	for id := range s.comments.state.Checked {
		s.comments.state.Checked[id] = time.Now().Add(-2 * time.Hour)
	}
	s.sweepComments(context.Background())
	if opened["fresh"] != 2 || opened["late"] != 1 {
		t.Errorf("opened %v after two hours, want only the fresh thread again", opened)
	}
	for _, it := range c.unread(time.Now(), "") {
		if it.ID == "t1_fresh" {
			t.Error("a comment already read came back")
		}
	}
	if opened["t1_fresh"] != 0 {
		t.Error("a comment was opened as though it were a post")
	}
}

func TestCommentSweepIsBounded(t *testing.T) {
	var posts []core.Item
	for i := range threadsPerSweep + 3 {
		posts = append(posts, threadPost("p"+strconv.Itoa(i), time.Hour))
	}
	n := 0
	s, _ := commentSweeper(t, func(core.Item) ([]core.Item, error) { n++; return nil, nil }, posts...)
	s.sweepComments(context.Background())
	if n != threadsPerSweep {
		t.Fatalf("opened %d threads, want %d", n, threadsPerSweep)
	}
	s.sweepComments(context.Background())
	if n != len(posts) {
		t.Errorf("opened %d threads over two sweeps, want the rest too", n)
	}
}

func TestCommentSweepOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		first, then int
	}{
		{"a refusal stops it and keeps it away", redditStatus(403), 1, 1},
		{"so does a rate limit", redditStatus(429), 1, 1},
		{"no network stops it until the next fetch", &url.Error{Op: "Get", URL: "x", Err: errors.New("down")}, 1, 2},
		{"one missing thread does not hold up the rest", redditStatus(404), 2, 2},
		{"nor does an unreadable one", errors.New("unreadable"), 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			s, _ := commentSweeper(t, func(core.Item) ([]core.Item, error) { n++; return nil, tc.err },
				threadPost("a", time.Hour), threadPost("b", time.Hour))
			s.sweepComments(context.Background())
			if n != tc.first {
				t.Fatalf("tried %d threads, want %d", n, tc.first)
			}
			s.sweepComments(context.Background())
			if n != tc.then {
				t.Errorf("tried %d threads after the next sweep, want %d", n, tc.then)
			}
		})
	}
}

func TestOneClosedThreadDoesNotStarveTheRest(t *testing.T) {
	var tried []string
	s, _ := commentSweeper(t, func(p core.Item) ([]core.Item, error) {
		tried = append(tried, p.ID)
		if p.ID == "closed" {
			return nil, redditStatus(403)
		}
		return nil, nil
	}, threadPost("closed", time.Hour), threadPost("open", 2*time.Hour))
	s.sweepComments(context.Background())
	s.comments.rest = time.Time{}
	s.sweepComments(context.Background())
	if got := strings.Join(tried, ","); got != "closed,open" {
		t.Errorf("tried %s, want the open thread once the rest is over", got)
	}
}

func TestCommentsToggle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.db")
	db, err := openFeedDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	store, err := loadCommentsDB(db)
	if err != nil {
		t.Fatal(err)
	}
	s := newSweeper(t.TempDir(), newTestCache(t), nil, nil, false, 0)
	post := func(form url.Values) int {
		rec := httptest.NewRecorder()
		handleComments(rec, postForm("/comments", form), store, s)
		return rec.Code
	}
	if code := post(url.Values{"app": {"reddit"}, "sub": {quietSub}, "on": {"1"}}); code != 200 {
		t.Fatalf("on = %d", code)
	}
	if len(s.wake) != 1 {
		t.Error("switching it on did not ask for a fetch")
	}
	if err := store.opened([]string{"abc"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	again, err := loadCommentsDB(db)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(again.subs(), ","); got != quietSub || again.state.Checked["abc"].IsZero() {
		t.Errorf("reloaded %+v", again.state)
	}
	for _, bad := range []url.Values{
		{"app": {"reddit"}, "on": {"1"}},
		{"app": {"x"}, "sub": {"@someone"}, "on": {"1"}},
		{"app": {"reddit"}, "sub": {quietSub}},
	} {
		if code := post(bad); code != 400 {
			t.Errorf("%v = %d, want 400", bad, code)
		}
	}
	post(url.Values{"app": {"reddit"}, "sub": {quietSub}, "on": {"0"}})
	if got := store.subs(); len(got) != 0 {
		t.Errorf("still fetching %v", got)
	}
}

func TestCommentsButton(t *testing.T) {
	for _, tc := range []struct {
		sel  feedSel
		subs []string
		want string
	}{
		{feedSel{Kind: "app", Key: "reddit", Sub: quietSub}, nil, ">fetch comments<"},
		{feedSel{Kind: "app", Key: "reddit", Sub: quietSub}, []string{quietSub}, ">stop fetching comments<"},
		{feedSel{Kind: "app", Key: "reddit"}, []string{quietSub}, ""},
		{feedSel{Kind: "app", Key: "x", Sub: "@someone"}, nil, ""},
	} {
		html := renderInput(t, pageInput{apps: []string{"reddit", "x"}, now: time.Now(), sel: tc.sel, commentSubs: tc.subs})
		has := strings.Contains(html, `id="subComments"`)
		if has != (tc.want != "") || !strings.Contains(html, tc.want) {
			t.Errorf("%+v with %v: button %t, want %q", tc.sel, tc.subs, has, tc.want)
		}
	}
}

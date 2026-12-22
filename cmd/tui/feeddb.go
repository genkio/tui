package main

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/genkio/tui/core"
	"github.com/genkio/tui/core/chartcache"
	sharedread "github.com/genkio/tui/core/readstore"
)

type feedDB struct {
	db   *sql.DB
	path string
}

func openFeedDB(path string) (*feedDB, error) {
	db, err := core.OpenFeedDB(path)
	if err != nil {
		return nil, err
	}
	return &feedDB{db: db, path: path}, nil
}

func readFeedCacheDB(path string) (*feedCache, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	store := &feedDB{db: db, path: path}
	cache, err := loadFeedCacheDB(store)
	if err != nil {
		return nil, err
	}
	cache.db = nil
	return cache, nil
}

func (s *feedDB) close() error { return s.db.Close() }

func (s *feedDB) migrateJSON() error {
	var done string
	err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'json_migrated'`).Scan(&done)
	if err == nil {
		return s.migratePluginJSON()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if data, err := os.ReadFile(core.StatePath("tui", "feed.json")); err == nil {
		var f feedFile
		if json.Unmarshal(data, &f) == nil {
			if err := s.replaceFeed(f); err != nil {
				return err
			}
		}
	}
	if data, err := os.ReadFile(core.StatePath("tui", "saved.json")); err == nil {
		var f savedFile
		if json.Unmarshal(data, &f) == nil {
			if err := s.replaceSaved(f.Items); err != nil {
				return err
			}
		}
	}
	var words []string
	if data, err := os.ReadFile(core.StatePath("tui", "keywords.json")); err == nil {
		var f keywordFile
		if json.Unmarshal(data, &f) == nil {
			words = f.Keywords
		}
	}
	var blocked []blockedItem
	if data, err := os.ReadFile(core.StatePath("tui", "blocked.json")); err == nil {
		var f blockedFile
		if json.Unmarshal(data, &f) == nil {
			blocked = f.Items
		}
	}
	if err := s.replaceBlocker(words, blocked); err != nil {
		return err
	}
	if _, err = s.db.Exec(`INSERT INTO metadata(key, value) VALUES('json_migrated', '1')`); err != nil {
		return err
	}
	return s.migratePluginJSON()
}

func (s *feedDB) migratePluginJSON() error {
	readStores := []struct {
		app  string
		path string
	}{
		{"x", core.StatePath("x-tui", "read.json")},
		{"reddit", core.StatePath("reddit-tui", "read.json")},
		{"douban", core.StatePath("douban-tui", "read.json")},
		{"bilibili", core.StatePath("bilibili-tui", "read.json")},
	}
	for _, store := range readStores {
		if err := sharedread.MigrateJSON(s.db, store.app, store.path); err != nil {
			return err
		}
	}
	return chartcache.MigrateJSON(s.db, "douban", core.StatePath("douban-tui", "charts.json"))
}

const itemColumns = `i.app,i.id,i.title,i.body,i.source,i.author,i.url,i.age,i.published_at,i.video,i.poster,i.video_seconds,i.audio,i.images_json,i.quote_json`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWire(row rowScanner, wire *core.Wire, extra ...any) error {
	var images, quote string
	dest := []any{
		&wire.App, &wire.ID, &wire.Title, &wire.Body, &wire.Source,
		&wire.Author, &wire.URL, &wire.Age, &wire.TS, &wire.Video,
		&wire.Poster, &wire.VidSecs, &wire.Audio, &images, &quote,
	}
	dest = append(dest, extra...)
	if err := row.Scan(dest...); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(images), &wire.Images); err != nil {
		return err
	}
	return json.Unmarshal([]byte(quote), &wire.Quote)
}

func writeItem(tx *sql.Tx, wire core.Wire, update bool) error {
	images, err := json.Marshal(wire.Images)
	if err != nil {
		return err
	}
	quote, err := json.Marshal(wire.Quote)
	if err != nil {
		return err
	}
	query := `INSERT INTO items(app,id,title,body,source,author,url,age,published_at,video,poster,video_seconds,audio,images_json,quote_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(app,id) DO NOTHING`
	if update {
		query = `INSERT INTO items(app,id,title,body,source,author,url,age,published_at,video,poster,video_seconds,audio,images_json,quote_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(app,id) DO UPDATE SET title=excluded.title,body=excluded.body,source=excluded.source,author=excluded.author,url=excluded.url,age=excluded.age,published_at=excluded.published_at,video=excluded.video,poster=excluded.poster,video_seconds=excluded.video_seconds,audio=excluded.audio,images_json=excluded.images_json,quote_json=excluded.quote_json`
	}
	_, err = tx.Exec(query,
		wire.App, wire.ID, wire.Title, wire.Body, wire.Source, wire.Author, wire.URL,
		wire.Age, wire.TS, wire.Video, wire.Poster, wire.VidSecs, wire.Audio, images, quote)
	return err
}

// setVidSecs records a clip length learned after the item was stored. One
// column on purpose: a saved item's copy is never written over the shared row
// (see replaceSaved, which inserts and leaves an existing row alone), and a
// length nobody stated at fetch time is no reason to start.
func (s *feedDB) setVidSecs(app, id string, secs int) error {
	_, err := s.db.Exec(`UPDATE items SET video_seconds=? WHERE app=? AND id=? AND video_seconds=0`, secs, app, id)
	return err
}

func (s *feedDB) putItem(wire core.Wire) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeItem(tx, wire, true); err != nil {
		return err
	}
	return tx.Commit()
}

func deleteUnreferencedItems(tx *sql.Tx) error {
	_, err := tx.Exec(`DELETE FROM items
WHERE NOT EXISTS (SELECT 1 FROM feed_items WHERE feed_items.app=items.app AND feed_items.id=items.id)
  AND NOT EXISTS (SELECT 1 FROM saved_items WHERE saved_items.app=items.app AND saved_items.id=items.id)
  AND NOT EXISTS (SELECT 1 FROM blocked_items WHERE blocked_items.app=items.app AND blocked_items.id=items.id)`)
	return err
}

func (s *feedDB) loadFeed() (feedFile, error) {
	f := feedFile{Status: map[string]appStatus{}}
	rows, err := s.db.Query(`SELECT ` + itemColumns + `,f.first_seen,f.read,f.read_at,f.synced,f.judged_at,f.worth,f.rank,f.interest,f.interest_for,f.gist_at
FROM feed_items f JOIN items i ON i.app=f.app AND i.id=f.id ORDER BY f.ordinal`)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var e feedEntry
		if err := scanWire(rows, &e.Wire, &e.FirstSeen, &e.Read, &e.ReadAt, &e.Synced, &e.JudgedAt, &e.Worth, &e.Rank, &e.Interest, &e.InterestFor, &e.GistAt); err != nil {
			return f, err
		}
		f.Items = append(f.Items, &e)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	rows, err = s.db.Query(`SELECT app, at, error, stale, capped FROM app_status`)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var app string
		var st appStatus
		if err := rows.Scan(&app, &st.At, &st.Err, &st.Stale, &st.Capped); err != nil {
			return f, err
		}
		f.Status[app] = st
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	_ = s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'swept'`).Scan(&f.Swept)
	return f, nil
}

func (s *feedDB) replaceFeed(f feedFile) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM feed_items`); err != nil {
		return err
	}
	for i, e := range f.Items {
		if e == nil {
			continue
		}
		if err := writeItem(tx, e.Wire, true); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO feed_items(app,id,first_seen,read,read_at,synced,judged_at,worth,rank,interest,interest_for,gist_at,ordinal) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			e.App, e.ID, e.FirstSeen, e.Read, e.ReadAt, e.Synced, e.JudgedAt, e.Worth, e.Rank, e.Interest, e.InterestFor, e.GistAt, i)
		if err != nil {
			return err
		}
	}
	if err := writeFeedStatus(tx, f); err != nil {
		return err
	}
	if err := deleteUnreferencedItems(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// updateFeed brings feed_items from was to f: rows added, changed or gone, and
// nothing else. A row keeps the ordinal it was inserted with, and a new one goes
// after every existing one, which is where the cache appends it.
func (s *feedDB) updateFeed(f feedFile, was, now map[string]feedEntry) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ord int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(ordinal),-1)+1 FROM feed_items`).Scan(&ord); err != nil {
		return err
	}
	for _, e := range f.Items {
		old, had := was[core.Key(e.App, e.ID)]
		if had && sameEntry(old, *e) {
			continue
		}
		if !had || !sameWire(old.Wire, e.Wire) {
			if err := writeItem(tx, e.Wire, true); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`INSERT INTO feed_items(app,id,first_seen,read,read_at,synced,judged_at,worth,rank,interest,interest_for,gist_at,ordinal) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(app,id) DO UPDATE SET first_seen=excluded.first_seen,read=excluded.read,read_at=excluded.read_at,synced=excluded.synced,judged_at=excluded.judged_at,worth=excluded.worth,rank=excluded.rank,interest=excluded.interest,interest_for=excluded.interest_for,gist_at=excluded.gist_at`,
			e.App, e.ID, e.FirstSeen, e.Read, e.ReadAt, e.Synced, e.JudgedAt, e.Worth, e.Rank, e.Interest, e.InterestFor, e.GistAt, ord)
		if err != nil {
			return err
		}
		if !had {
			ord++
		}
	}
	for k, e := range was {
		if _, ok := now[k]; ok {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM feed_items WHERE app=? AND id=?`, e.App, e.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM items WHERE app=? AND id=?
  AND NOT EXISTS (SELECT 1 FROM saved_items WHERE saved_items.app=items.app AND saved_items.id=items.id)
  AND NOT EXISTS (SELECT 1 FROM blocked_items WHERE blocked_items.app=items.app AND blocked_items.id=items.id)`, e.App, e.ID)
		if err != nil {
			return err
		}
	}
	if err := writeFeedStatus(tx, f); err != nil {
		return err
	}
	return tx.Commit()
}

// sameEntry and sameWire compare field by field: reflect.DeepEqual took most of
// a save's time across a backlog of tens of thousands. A field added to any of
// the three has to be added here (TestSameEntrySeesEveryField says which).
func sameEntry(a, b feedEntry) bool {
	if !sameWire(a.Wire, b.Wire) {
		return false
	}
	return a.FirstSeen == b.FirstSeen && a.Read == b.Read && a.ReadAt == b.ReadAt &&
		a.Synced == b.Synced && a.JudgedAt == b.JudgedAt && a.Worth == b.Worth &&
		a.Rank == b.Rank && a.Interest == b.Interest && a.InterestFor == b.InterestFor &&
		a.GistAt == b.GistAt
}

func sameWire(a, b core.Wire) bool {
	if !slices.Equal(a.Images, b.Images) {
		return false
	}
	if (a.Quote == nil) != (b.Quote == nil) {
		return false
	}
	if a.Quote != nil {
		qa, qb := a.Quote, b.Quote
		if qa.Source != qb.Source || qa.Author != qb.Author || qa.Text != qb.Text ||
			qa.URL != qb.URL || qa.Video != qb.Video || qa.Poster != qb.Poster ||
			qa.VidSecs != qb.VidSecs || !slices.Equal(qa.Images, qb.Images) {
			return false
		}
	}
	return a.App == b.App && a.ID == b.ID && a.Title == b.Title && a.Body == b.Body &&
		a.Source == b.Source && a.Author == b.Author && a.URL == b.URL && a.Age == b.Age &&
		a.TS == b.TS && a.Type == b.Type && a.Video == b.Video && a.Poster == b.Poster &&
		a.VidSecs == b.VidSecs && a.Audio == b.Audio
}

func writeFeedStatus(tx *sql.Tx, f feedFile) error {
	if _, err := tx.Exec(`DELETE FROM app_status`); err != nil {
		return err
	}
	for app, st := range f.Status {
		_, err := tx.Exec(`INSERT INTO app_status(app,at,error,stale,capped) VALUES(?,?,?,?,?)`, app, st.At, st.Err, st.Stale, st.Capped)
		if err != nil {
			return err
		}
	}
	_, err := tx.Exec(`INSERT INTO metadata(key,value) VALUES('swept',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, f.Swept)
	return err
}

func (s *feedDB) loadSaved() ([]savedItem, error) {
	rows, err := s.db.Query(`SELECT ` + itemColumns + `,s.saved_at,s.pos,s.pos_src
FROM saved_items s JOIN items i ON i.app=s.app AND i.id=s.id ORDER BY s.ordinal`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []savedItem
	for rows.Next() {
		var item savedItem
		if err := scanWire(rows, &item.Wire, &item.SavedAt, &item.Pos, &item.PosSrc); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *feedDB) replaceSaved(items []savedItem) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM saved_items`); err != nil {
		return err
	}
	for i, item := range items {
		if err := writeItem(tx, item.Wire, false); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO saved_items(app,id,saved_at,pos,pos_src,ordinal) VALUES(?,?,?,?,?,?)`, item.App, item.ID, item.SavedAt, item.Pos, item.PosSrc, i)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM item_tags
WHERE NOT EXISTS (SELECT 1 FROM saved_items WHERE saved_items.app=item_tags.app AND saved_items.id=item_tags.id)`); err != nil {
		return err
	}
	if err := deleteUnreferencedItems(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// storedGist is one read discussion on disk. The prose outlives the process
// that wrote it: a gist is a minute of somebody else's time, asked for so it can
// be come back to, and a restart that emptied the chip would have set the item
// aside for nothing.
type storedGist struct {
	App, ID   string
	Lang      string
	HTML      string
	Count     int
	Generated string
	// The item itself, written alongside. A gist can land before the cache has
	// next saved itself — the ask is a minute old and a sweep may not have been
	// — and the row the gist hangs off has to exist by then or the write is
	// refused and the reading lost.
	Item core.Wire
}

func (s *feedDB) loadGists() ([]storedGist, error) {
	rows, err := s.db.Query(`SELECT app,id,lang,html,comments,generated FROM gists`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedGist
	for rows.Next() {
		var g storedGist
		if err := rows.Scan(&g.App, &g.ID, &g.Lang, &g.HTML, &g.Count, &g.Generated); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *feedDB) putGist(g storedGist) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if g.Item.App != "" && g.Item.ID != "" {
		if err := writeItem(tx, g.Item, false); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO gists(app,id,lang,html,comments,generated) VALUES(?,?,?,?,?,?)
ON CONFLICT(app,id,lang) DO UPDATE SET html=excluded.html,comments=excluded.comments,generated=excluded.generated`,
		g.App, g.ID, g.Lang, g.HTML, g.Count, g.Generated)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// loadDigests reads every batch briefing back, oldest first, with the items
// each one read. The cleared ones come back too: what they read is what keeps
// the next run from summarizing the same items over again.
func (s *feedDB) loadDigests() ([]*storedDigest, error) {
	rows, err := s.db.Query(`SELECT id,lang,html,count,generated,marked FROM digests ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*storedDigest
	byID := map[int64]*storedDigest{}
	for rows.Next() {
		var d storedDigest
		if err := rows.Scan(&d.ID, &d.Lang, &d.HTML, &d.Count, &d.Generated, &d.Marked); err != nil {
			return nil, err
		}
		out = append(out, &d)
		byID[d.ID] = &d
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items, err := s.db.Query(`SELECT digest_id,app,id FROM digest_items ORDER BY digest_id, ordinal`)
	if err != nil {
		return nil, err
	}
	defer items.Close()
	for items.Next() {
		var id int64
		var it digestItem
		if err := items.Scan(&id, &it.App, &it.ID); err != nil {
			return nil, err
		}
		if d, ok := byID[id]; ok {
			d.Items = append(d.Items, it)
		}
	}
	return out, items.Err()
}

// putDigest writes a new digest and the batch it read, and hands back the id
// the row was given.
func (s *feedDB) putDigest(d *storedDigest) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO digests(lang,html,count,generated,marked) VALUES(?,?,?,?,?)`,
		d.Lang, d.HTML, d.Count, d.Generated, d.Marked)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for i, it := range d.Items {
		if _, err := tx.Exec(`INSERT INTO digest_items(digest_id,app,id,ordinal) VALUES(?,?,?,?)`, id, it.App, it.ID, i); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

// updateDigest replaces the prose of a digest that has been written again. The
// batch is untouched: a retry is the same items read a second time, which is
// the whole of what tells it from the next run.
func (s *feedDB) updateDigest(d *storedDigest) error {
	_, err := s.db.Exec(`UPDATE digests SET lang=?,html=?,count=?,generated=? WHERE id=?`,
		d.Lang, d.HTML, d.Count, d.Generated, d.ID)
	return err
}

func (s *feedDB) markDigest(id int64, at string) error {
	_, err := s.db.Exec(`UPDATE digests SET marked=? WHERE id=?`, at, id)
	return err
}

// The language the automatic digests are written in. Kept on the server rather
// than in the browser like the rest of the summary language setting: these runs
// happen on a fetch, with no page open to ask. It is whatever the last page to
// read one was set to.
func (s *feedDB) loadDigestLang() (string, error) {
	var lang string
	err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'digest_lang'`).Scan(&lang)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return lang, err
}

func (s *feedDB) saveDigestLang(lang string) error {
	_, err := s.db.Exec(`INSERT INTO metadata(key,value) VALUES('digest_lang',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, lang)
	return err
}

// interests is the reader's own list of what they are following at the moment,
// in the metadata table rather than a table of its own: it is one string, it is
// edited whole in a textarea, and a row per line would be a schema for
// something that has no structure.
func (s *feedDB) loadInterests() (string, error) {
	var text string
	err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'interests'`).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return text, err
}

func (s *feedDB) saveInterests(text string) error {
	_, err := s.db.Exec(`INSERT INTO metadata(key,value) VALUES('interests',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, text)
	return err
}

func (s *feedDB) loadPins() ([]pin, error) {
	var text string
	err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'pins'`).Scan(&text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return decodePins(text)
}

func (s *feedDB) savePins(pins []pin) error {
	text, err := json.Marshal(pins)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO metadata(key,value) VALUES('pins',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(text))
	return err
}

func (s *feedDB) loadComments() (commentState, error) {
	var text string
	err := s.db.QueryRow(`SELECT value FROM metadata WHERE key = 'comments'`).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return commentState{}, nil
	}
	if err != nil {
		return commentState{}, err
	}
	var st commentState
	if err := json.Unmarshal([]byte(text), &st); err != nil {
		return commentState{}, fmt.Errorf("stored comment picks: %w", err)
	}
	return st, nil
}

func (s *feedDB) saveComments(st commentState) error {
	text, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO metadata(key,value) VALUES('comments',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(text))
	return err
}

func (s *feedDB) loadBlocker() ([]string, []blockedItem, error) {
	rows, err := s.db.Query(`SELECT keyword FROM keywords ORDER BY ordinal`)
	if err != nil {
		return nil, nil, err
	}
	var words []string
	for rows.Next() {
		var word string
		if err := rows.Scan(&word); err != nil {
			rows.Close()
			return nil, nil, err
		}
		words = append(words, word)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	rows, err = s.db.Query(`SELECT ` + itemColumns + `,b.blocked_at,b.keyword
FROM blocked_items b JOIN items i ON i.app=b.app AND i.id=b.id ORDER BY b.ordinal`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var items []blockedItem
	for rows.Next() {
		var item blockedItem
		if err := scanWire(rows, &item.Wire, &item.BlockedAt, &item.Keyword); err != nil {
			return nil, nil, err
		}
		items = append(items, item)
	}
	return words, items, rows.Err()
}

func (s *feedDB) replaceBlocker(words []string, items []blockedItem) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM keywords`); err != nil {
		return err
	}
	for i, word := range words {
		if _, err := tx.Exec(`INSERT INTO keywords(keyword,ordinal) VALUES(?,?)`, word, i); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM blocked_items`); err != nil {
		return err
	}
	for i, item := range items {
		if err := writeItem(tx, item.Wire, false); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO blocked_items(app,id,blocked_at,keyword,ordinal) VALUES(?,?,?,?,?)`, item.App, item.ID, item.BlockedAt, item.Keyword, i)
		if err != nil {
			return err
		}
	}
	if err := deleteUnreferencedItems(tx); err != nil {
		return err
	}
	return tx.Commit()
}

const (
	// The synced snapshot is compressed. A sync client re-uploads the whole file
	// every time it changes, and gzip cuts a twenty-odd megabyte database to
	// roughly a third of that.
	syncSnapshotName = "feed.db.gz"
	// What the snapshot was called before it was compressed.
	legacySnapshotName = "feed.db"
)

func syncSnapshotPath() string {
	dir := core.SyncDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, syncSnapshotName)
}

// snapshot writes a compressed copy of the database to path. Both the VACUUM and
// the gzip land next to the live database rather than in the sync directory: a
// sync client watching that directory would otherwise see a multi-megabyte file
// grow in place and start uploading it mid-write, which fails the upload's
// per-chunk hash check and can wedge the whole sync. Only the finished artifact
// moves in, by a rename the client can only ever observe as complete.
func (s *feedDB) snapshot(path string) error {
	if path == "" || path == s.path {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	stage := s.path + ".snapshot"
	defer os.Remove(stage)
	if err := os.Remove(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := s.db.Exec(`VACUUM INTO ?`, stage); err != nil {
		return err
	}
	packed := stage + ".gz"
	if err := gzipFile(stage, packed); err != nil {
		return err
	}
	if err := os.Rename(packed, path); err != nil {
		// A sync directory on another volume cannot take a rename. Nothing there
		// is atomic, so fall back to the copy this replaced.
		if copyErr := copyFile(packed, path); copyErr != nil {
			os.Remove(packed)
			return err
		}
		os.Remove(packed)
	}
	if legacy := filepath.Join(filepath.Dir(path), legacySnapshotName); legacy != path {
		os.Remove(legacy)
	}
	return nil
}

func prepareFeedDB() (*feedDB, string, error) {
	live := core.FeedDBPath()
	syncPath := syncSnapshotPath()
	if syncPath != "" {
		if _, err := os.Stat(live); errors.Is(err, os.ErrNotExist) {
			if err := restoreSnapshot(live); err != nil {
				return nil, "", fmt.Errorf("restore feed database: %w", err)
			}
		}
	}
	store, err := openFeedDB(live)
	if err != nil {
		return nil, "", err
	}
	if err := store.migrateJSON(); err != nil {
		store.close()
		return nil, "", fmt.Errorf("migrate JSON state: %w", err)
	}
	return store, syncPath, nil
}

// restoreSnapshot seeds a missing live database from the sync directory. A sync
// directory written by an older build still holds an uncompressed snapshot.
func restoreSnapshot(dst string) error {
	dir := core.SyncDir()
	if dir == "" {
		return nil
	}
	packed := filepath.Join(dir, syncSnapshotName)
	if _, err := os.Stat(packed); err == nil {
		return gunzipFile(packed, dst)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := copyFile(filepath.Join(dir, legacySnapshotName), dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readableSyncSnapshot hands back a plain sqlite path for the synced snapshot,
// unpacking the compressed one into a temporary file the caller cleans up.
// Reached only on a machine that has no live database of its own yet.
func readableSyncSnapshot() (string, func(), error) {
	dir := core.SyncDir()
	if dir == "" {
		return "", nil, os.ErrNotExist
	}
	packed := filepath.Join(dir, syncSnapshotName)
	if _, err := os.Stat(packed); err != nil {
		legacy := filepath.Join(dir, legacySnapshotName)
		if _, err := os.Stat(legacy); err != nil {
			return "", nil, err
		}
		return legacy, func() {}, nil
	}
	tmp, err := os.CreateTemp("", "tui-snapshot-*.db")
	if err != nil {
		return "", nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", nil, err
	}
	if err := gunzipFile(packed, tmp.Name()); err != nil {
		os.Remove(tmp.Name())
		return "", nil, err
	}
	return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
}

func gzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	if _, err := io.Copy(zw, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

func gunzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".unpack-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, zr)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		os.Remove(tmp)
		return errors.Join(copyErr, closeErr)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".restore-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		os.Remove(tmp)
		return copyErr
	}
	if closeErr != nil {
		os.Remove(tmp)
		return closeErr
	}
	return os.Rename(tmp, dst)
}

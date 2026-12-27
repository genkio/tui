# tui

A feed service with terminal and web clients, plus standalone cookie-stealth
TUIs for the sites I read daily:

| App                      | What it is                                  |
| ------------------------ | ------------------------------------------- |
| **all**                  | Every app's unread items in one merged, time-sorted feed |
| [`x`](plugins/x/README.md)               | x.com home timelines (For You / Following)  |
| [`inoreader`](plugins/inoreader/README.md) | Inoreader unread article triage             |
| [`slack`](plugins/slack/README.md)         | Slack unread messages and threads           |
| [`folo`](plugins/folo/README.md)           | Folo pending (unread) article triage        |
| [`reddit`](plugins/reddit/README.md)       | Reddit home timeline                         |
| [`douban`](plugins/douban/README.md)       | Douban following timeline (友邻广播)          |
| [`bilibili`](plugins/bilibili/README.md)   | bilibili 动态: video posts of who you follow  |

The whole family ships as one binary; each app is a plugin under `plugins/`.

## Install

```sh
brew install genkio/tap/tui
tui serve              # start the feed service
tui                    # open its terminal client
```

Log into an app with `tui <app> --auth` (e.g. `tui x --auth`): it opens a
Chromium-family browser (Helium, Brave, Chrome, Chromium, Edge, …) to capture
your session, so install one if you haven't. Credentials and settings live in
`~/.config/tui/env`. Reading a story with `o` uses
[carbonyl](https://github.com/genkio/carbonyl), installed as a dependency.

### Searching what is stored

The magnifier in the header opens a search over everything the server holds,
read or not, as far back as the first fetch. What the blocked keywords caught is
left out. **titles**, **content** and **summaries** say where to look, in any
combination; an x post has no title of its own, so **titles** reads all of it.
Nothing on a results page is marked read by being scrolled past.

**search** finds the items that carry every word you type, newest first. Words
match anywhere, inside longer ones too ("art" finds "start"), and quotes keep a
phrase together. The source chips narrow what it found. It holds the newest 5000
matches. The page has a URL of its own (`/?q=iphone+agent&in=title&in=body`),
and `&json=1` gives the same as JSON.

**ask** is for a question. The model turns it into up to a dozen searches, in
English, Chinese and Japanese, and reads the best 80 items they find. The answer
sits over those items, the ones it cites first. That takes about 20 seconds, and
sends the question and those items to the same ChatGPT account the summaries use
(see **Summarizing a backlog**). The last 20 answers are kept until the server
restarts.

### Signing in again from the web UI

A session that expires while you are away from the server can be renewed from
the page. The warning over the feed links to it, and the settings dialog lists
every service. It opens the login browser on the server, the same profile
`--auth` uses, and shows it on the page: tap, scroll and type into it, sign in,
then tap **I'm signed in**. If the profile is still signed in, that is found out
by itself and there is nothing to do. The new session is tried against the
service first, and the old one is kept if it is refused.

It works only over https (`tailscale serve`) or on the server itself. One login
browser is open at a time, and it closes after five minutes without input. A screen lock on the server does
not get in the way. A passkey or Touch ID does, and so does a QR code meant for
the phone you are holding: pick a password or a texted code there. A slider
puzzle needs **drag** switched on first.

### Syncing state between devices

Point `TUI_SYNC_DIR` (or `tui serve --sync-dir <dir>`) at a synced folder to carry
sessions, settings, read marks, and a snapshot of the feed database across
machines:

```sh
export TUI_SYNC_DIR=~/Dropbox/tui
tui serve                           # or: tui serve --sync-dir ~/Dropbox/tui
```

```
$TUI_SYNC_DIR/
  env                          credentials for every app, and TYPESAFE_API_KEY (chmod 600)
  feed.db                      snapshot of the feed database
  config/<app>-tui/config.toml per-app settings
  kept/                        what the web UI's keep saved (see below)
  plugins/                     custom plugins, one parser file each (see below)
```

Migrate existing state once:

```sh
mkdir -p "$TUI_SYNC_DIR"
mv ~/.config/tui/env "$TUI_SYNC_DIR/env"
for d in ~/.local/state/*-tui; do mkdir -p "$TUI_SYNC_DIR/state/$(basename $d)" && mv $d/* "$TUI_SYNC_DIR/state/$(basename $d)/"; done
```

The flag also works on a standalone app (`tui x --sync-dir <dir>`). Terminal
and web feed clients do not need it because they never open the database or
read credentials. The browser login profile
(`~/.config/tui/profile`) deliberately stays local: live Chromium profiles
don't survive file syncing, and the captured session values in `env` are what
the apps actually use. Feed content, plugin read marks, saved and blocked
items, keywords, and the Douban chart cache all live in the local database.
The server snapshots it into the sync directory after each fetch.

### Keeping videos and podcasts on the server

With a sync dir and a download server running on the same machine, a video
card's **keep** stops being a browser download: the server hands the video (x,
reddit, bilibili, YouTube, redgifs) to the download server, which fetches it
into `$TUI_SYNC_DIR/kept/`. A podcast card gets a keep too, for its episode.
Files are named after the video's title, or the post's text when it has none;
`kept/.keeps.json` records which file belongs
to which post. The button then reads *keeping…*, *kept*, or *error* (tap it
for why). Point it at the download server in the env file:

```sh
export TUI_KEEP_URL='http://127.0.0.1:9000'
```

The download server is anything that answers two routes:

- `POST /api/saves` with JSON `{"url", "dir", "name", "title"}`: download
  `url` into `dir` as `name` plus the file's extension, where a `{title}` in
  `name` is the video's own title, or `title` when it has none. Answers `202`
  with `{"id", "status"}`.
- `GET /api/saves/{id}`: `{"id", "status", "path", "error"}`, with `status`
  one of `queued`, `downloading`, `done` or `error`, and `path` the saved file
  once it is `done`.

## Use

```sh
tui serve --sync-dir ~/Dropbox/tui  # database owner and background fetcher
tui                                   # terminal All client on localhost
tui web                               # open the web client on localhost
```

The clients default to `http://127.0.0.1:8080`. Point either one at another
machine with `--server URL`, or set `TUI_SERVER_URL`. Standalone apps remain
available by name: `tui x`, `tui reddit`, and so on.

### Running it as a macOS service

From a source checkout, `make service` builds everything and installs
`tui serve --sync-dir ...` as a launchd login agent (`com.genkio.tui`), so it
starts at boot and comes back if it crashes. It runs the binaries in this
checkout, with the `PATH` of the shell that installed it.

```sh
make service            # install (or reinstall) and start
make restart            # rebuild and restart after a code change
make logs               # follow ~/Library/Logs/tui.log
make service-uninstall  # stop it and remove it from login
```

## The `all` timeline

Bare `tui` opens **all**: one feed of the unread items from every logged-in
reader app (`x`, `inoreader`, `folo`; slack is a chat model, not a stream),
merged and sorted newest-first, each row tagged with a colored source chip
(`𝕏`, `ino`, `folo`, `rdt`). It's the whole morning's backlog in one place.

Triage works exactly like the individual apps: `j`/`k` move (and mark the row
you leave read), `space` expands the body inline, `o`/`O` read it in carbonyl,
`b` opens the browser, `c` copies the URL, `s` saves it, and `tab` shows the source names
(`@handle` / feed title, hidden by default so rows are all content), `R`
reloads the service cache, and `q` quits. Marking a row read posts it to the
service, which records it in `feed.db` and flushes it to the source in the
background. The web and terminal clients therefore read the same backlog.
Video titles start with `🎬`; audio titles start with `🔊`. Text items have no
prefix.

Sorting is by publish time: x and Folo carry an exact timestamp; Inoreader
exposes only a relative age (`2h`), so its items are placed from that. An item
with no resolvable time sinks to the bottom rather than jumping the queue.

Which apps qualify is a single `feed` flag in the app registry, so a
new reader app joins the merged feed as soon as it implements the `make json` /
`make mark-read` contract and flips that flag on.

```sh
make build    # build tui and every standalone app binary
make x        # build just one (also: make inoreader, make slack)
make clean
```

## Feed service and web view

The same `all` timeline is available as a mobile-friendly web page, so you can
triage from your phone or any other device on your Tailscale network:

```sh
tui serve --sync-dir ~/Dropbox/tui
tui serve --addr :9000 --fetch-every 30m
tui serve --drain-inoreader=false
tui web
tui web --server http://100.121.244.89:8080
```

`tui serve` listens on `0.0.0.0:8080` by default, fetches immediately, and then
fetches every ten minutes with jitter. It serves the API and HTML application
from the same address. `tui web` only opens that address in the local browser;
it does not start another process.

The live database stays at `~/.local/state/tui/feed.db` (or
`$XDG_STATE_HOME/tui/feed.db`). When a sync directory is set, every completed
fetch writes a consistent SQLite snapshot to `$TUI_SYNC_DIR/feed.db`, then
atomically replaces the old snapshot.
If the local database is missing, startup restores that snapshot. Without a
sync directory, the database remains local and no snapshot is made.

The first startup imports the old `feed.json`, `saved.json`, `keywords.json`,
`blocked.json`, each plugin's `read.json`, and Douban's `charts.json`. It leaves
them alone during import. Once the server starts and the synced `feed.db`
snapshot exists, those legacy JSON state files can be deleted.

The server binds `0.0.0.0` by default so your other devices reach it, and
prints the URL to open when `tailscale` is on PATH. There is no password: it
answers this machine, its tailnet and the local network, so run it on a network
you trust. It refuses the internet, whether through a forwarded port,
`tailscale funnel` or another tunnel. It exposes only
the merged `all` view (no per-app views, no login flow): each logged-in feed
app's unread items, newest-first. Reading happens by scrolling, like the
terminal: a card is marked read the moment it scrolls fully off the top of the
screen and is muted (greyed) in place — it stays in the list so you can see
what you've read. Long posts are clipped, and the ellipsis is followed by a
**"+N words"** count that expands the rest when tapped (a **less** button in
the footer collapses it again). Each card's footer has a **link icon** that
opens the original post in a new tab (the only way to leave the page) and a
**share** button that hands the post to your phone's share sheet (falling back
to copying it where the browser has no share API), and a **link** that opens
that one item on a page of its own (see **One item, one URL**). Attached media plays on the
page: a video (or a linked YouTube clip) as a click-to-play player, a podcast
episode from a reader as an audio bar. A reddit post whose video lives on
**redgifs** is only a link, so its footer gets a **video** button instead: tap
it and the server resolves the clip and plays it on the card, tap again to put
it away — it is fetched once, so bringing it back costs nothing. A **bilibili**
post is the same problem one step further on: its mp4 hides behind a play-URL
call and its CDN refuses anyone without a `bilibili.com` Referer, which a page
cannot forge — so the card's player points at the server's own `/bili` route,
which resolves the video, streams it with the headers bilibili wants, and passes
`Range` through so seeking and rotate-to-fullscreen work as they do for any
other clip. **keep** asks that route for the same bytes as a download. Playback is
set once for the whole feed from any card's footer — **2×** by default, tapped
down to 1× — and video also starts muted, where an episode never does. The
badge in the player's corner states how long the clip runs before a tap
downloads any of it, then counts down what's left of it once it's playing. A
**loop** button at the end of the row repeats video (off by default). A footer
with a player in it outgrows a phone, so the row scrolls sideways. Since
scroll-to-read can't reach the last few cards, a **mark all read** button sits
at the end of the feed to clear the full backlog in one tap. x's **For You** is a
chip of its own in the header, in black beside x's blue one: it is a source like
any other (see **x has two of them** below). Read state stays consistent between
the TUI and the page — mark something read and it's read in the app too (see
**The backlog cache** below for the one place that changes). Items are sorted
**oldest-first** (triage in the order they arrived), and the saved list is
ordered by **when you saved things, newest first**. At the far end of the
header is the order the feed is in — **↑ oldest** or **↓ newest** — and tapping
it turns the whole backlog around, whichever chip is on (`?order=desc` is the
same thing by hand). The order is the server's to do, since a page carries only
a window of the backlog, but the browser remembers which one you asked for and
asks for it again on the next visit. Beside it is the shape the feed is in —
**▤ list** or **▭ deck** — which works the same way (see **Swipe mode**). The
page uses the Inter webfont (with system fallbacks) for a polished read.

Where the page starts is the page's business, not the browser's: a card is
marked read by scrolling past it, so a reload that came back at the old offset
(Firefox does this) would report every card above it as read without you having
seen any of them. So the feed asks for no scroll restoration and starts at the
top of what's left, and any card that is somehow already above the viewport is
exempt until it has actually been on screen. Reads are batched for a moment
before they're sent, and leaving inside that window — a refresh, a closed tab —
sends them with a beacon rather than losing them.

Above the first card is one wrapping row of **chips**: a group for the
**source** (`𝕏`, `rdt`, `ino`, …) followed by one for what the item carries
(**text**, **video**, **short**, **audio**), each chip counting the unread items
it would bring — so reading takes the chip numbers down alongside the header's.
**video** meaning something to sit down and watch, so a clip the source says runs
under **five minutes** files as **short** instead: a timeline is full of
twenty-second loops attached to a sentence, and counting those as video makes the
chip promise a screenful of watching and deliver scrolling. A short still plays
on its card, length badge and keep link and all, and a clip whose length nobody
reported (a linked YouTube video, a redgifs one) stays a video, since not knowing
how long something runs is not knowing that it is short. One is on at a time,
and tapping it loads a page of that chip's items and nothing else
(`?app=reddit`, `?type=video`), so the counts always say what a pick would bring
rather than what is left of it. The header's own count stays every source's
unread whichever chip is on — the chips already say what each one holds, and
repeating the picked one there would leave nothing stating the whole. Any marks
that haven't reached the server yet are flushed before the page goes.

The row opens with **all**, which is the whole feed: it counts every source's
backlog, it is the chip that is on when nothing narrows the page, and it is the
way back from a pick. (Tapping the picked chip a second time still does the same
thing.) It replaces the old **clear** link, which sat at the far end of the row
saying the same thing from further away.

A chip with anything unread behind it is drawn as a **pair**: the label picks,
and the ✦ beside it asks for a briefing of everything the chip counts (see
**Summarizing a backlog**). That holds for **all** too — its ✦ briefs every
source at once, which is the only briefing that can say what the day was about
rather than what one service's day was about. A chip at zero is only a chip:
there is nothing there to brief anybody on.

x has two chips: its own in blue and a **black** one wearing the same `𝕏`. The
black one is For You, and it is a source like the blue one in every way — its own
count, status light, briefing and mark-all — because it is swept into the backlog
like everything else (see **x has two of them**). The color is what tells them
apart; the black chip's tooltip says which it is.

Two sources arrive already sorted into streams, and picking one of them opens a
**second row** underneath: reddit's subreddits, Inoreader's feeds, each with its
own count (`?app=reddit&sub=r%2Fgolang`). It stacks on the source pick rather
than replacing it, so the row is a way into one subreddit without leaving
reddit, and tapping the one that is on hands the whole source back. They are
sorted busiest first and trimmed to a **single line** — a source can carry
dozens, and a block of chips that pushes the first card off the screen is worse
than not offering the narrowing at all — with the rest behind **+N more**, which
says **less** once it's open. Reading a card there takes the stream's chip, the
source chip and the header's count down together.

On the feed a source chip is also that service's **status light**: its count is
green when the last sweep of it worked and red when it didn't, so a stale number
looks stale. Every logged-in app gets a chip whether or not it has anything on
the page — a service that failed to fetch has nothing to show and is exactly the
one worth seeing — and anything still cached from an app you've since logged out
of keeps a chip too, just without a colour. On the saved list, read off disk with
no service to be up or down, the chips are plain: there, a group that would light
up the whole list narrows nothing and isn't drawn, so a saved list of one kind
from one app gets no chips at all.

The saved header's **full** / **compact** control switches between complete
cards and title-only rows. The mode rides in the URL, so source and type chips
keep it while narrowing the saved list; compact rows still link to the original
item but leave bodies, media, controls, and tags out.

The chips are also what **mark all read** applies to: with one on, the page is
that chip's items alone, so it clears those and leaves the rest unread — you can
sweep reddit away and keep the articles for later. The server applies that pick
to the complete SQLite backlog, not only the 100 list cards or 20 deck cards sent
to the browser.

A saved item also remembers **where you left off**. The position in its player
is posted back as you watch or listen and rides along in `feed.db`, so
reopening the list picks up there — on the same phone, or on another device
reading the same synced store. It covers video, podcast audio, redgifs clips
and YouTube embeds alike, and pins the position to the stream it belongs to, so
a card carrying both a clip and an episode can't resume the wrong one. Getting
within ten seconds of the end counts as finished rather than paused, so the
next visit starts it over instead of dropping you at the credits. Feed cards
resume too when the item is already saved.

The page is server-rendered and responsive (cards stack full-width, tap-sized
targets, follows your phone's light/dark theme). A feed page comes off the
cache and is instant to fetch, but a chip over a few hundred cards still has to
render them, so a tap puts a **loading…** cover over the page you tapped from
rather than leaving it looking idle. `?json=1` returns the whole backlog as JSON for
scripts (no window). Runs indefinitely until you Ctrl-C.

### Installing it, and reading the saved list offline

The page is a **progressive web app**: it ships a manifest and an icon, so
**Add to Home Screen** (iOS) or **Install** (Chrome) gives it a launcher of its
own and opens it without browser chrome.

**This needs an https address.** No browser will install a page, or run the
service worker behind the offline reading, over plain http — so the tailnet
address `tui serve` prints (`http://100.x.y.z:8080/`) cannot do either, however
well it works for reading in a tab. Tailscale publishes one for you:

```sh
tailscale serve --bg 8080
```

That fronts the same server at `https://<machine>.<tailnet>.ts.net/` with a real
certificate. `tui serve` looks for it at startup and prints it as the address to
open on a phone, or prints the command above when there isn't one yet.

What the worker buys is the **saved list on a train**. It keeps the last saved
page the server handed over, each saved item's own page, and the stills those
cards would draw, so opening the app with the server out of reach opens on what
you kept rather than on an error. The feed itself is not cached: it is a view of
a backlog only the server holds, and a cached copy of it would be a list of
things you cannot mark read — so offline the feed falls back to the saved list
and says why. A server that answers badly counts as out of reach too: restart
`tui serve` behind `tailscale serve` and the proxy answers 502 for a few
seconds, which hands over the cached list rather than the proxy's error page.

Priming happens on its own. Every page you open while the server is reachable
refreshes the cached saved list, and opening the saved list caches its items and
their images too, up to a few hundred stills (oldest dropped first). Video is
never cached: a clip is tens of megabytes and the offline promise is reading, not
watching. The saved list ends with a line saying what is actually kept — how
many items and images would survive the server going away — since a page that
works online looks exactly like one that will not work offline. When the worker
is not running at all, the page says so under the header instead, and says which
of the ordinary reasons it is: not on https, a browser with no service worker (a
private tab, or one set to block website data), a registration that failed, or a
worker that is installed but does not take charge until the next load.

A page is read to the end inside the worker before the browser sees any of it.
That costs the saved list its progressive render and buys the thing a cache is
for: a request resolves as soon as its headers land, so a page handed straight
over is a stream still arriving, and a tailnet over cellular drops those — the
list paints half a screen and the browser replaces it with **"the network
connection was lost"**, too late for any cached copy to help. Buffered, a
dropped connection is just another miss, and the cache answers it.

A page also stops waiting for a slow server after six seconds and shows the
cached list instead. A tailnet that is up answers in milliseconds; one that is
half up — the phone has bars, the laptop at home is asleep — can leave a request
hanging for a minute, which is a minute of looking at nothing when the answer
was on the device all along. The request is left running, so whatever it brings
back still refreshes the cache.

Nothing the worker does can fail into a broken page: a cache that will not open
(a private tab, a browser out of room) falls through to the network rather than
becoming a connection error of its own making.

Whether the server is in reach is decided by the same status poll that raises the
failed-run banner, once a minute — `navigator.onLine` cannot answer it, since a
phone on a train has a connection and what it lacks is the machine at home. When
the poll fails, a banner under the header says the page is what was last cached
and that nothing can be saved, tagged or marked read until the server is back.
Those actions still fail loudly rather than queueing: a read mark that sat in a
phone for a day and landed on a backlog three fetches younger is worse than one
you take again.

### The backlog cache

A page load used to scrape all six services before it sent a byte, which is why
refreshing took the best part of a minute, and why the unread count was never
the real one: each app hands over its newest page (40-50 items) and no more.

Now a background sweeper does the fetching, every **15 minutes** by default and
jittered ±15% so the requests don't arrive on a machine-perfect cadence (the
services within one sweep are spread out too). What it finds accumulates in
the `feed_items` table in the local `feed.db`, keyed by app and id, and a page
load reads that database. Two things follow: the page is as fast as the saved
list already was, and
the count is the **real** backlog, because it grows across sweeps instead of
being replaced by one. The count says `fetching…` while a sweep is in flight
and how stale the last one is otherwise (`4m`); tapping it opens settings.

The scrolling list carries at most **100 cards** and the swipe deck carries
**20**. The header and chips still count the complete backlog. Finishing a
partial deck flushes its read marks and loads the next 20. Mark-all applies to
the complete filtered backlog rather than either client window.

**Read marks are ours now.** Marking something read writes to the cache and the
request returns; carrying it to the app's own `--mark-read` is a background job,
retried until it lands, across a restart included. That's what makes marking a
few hundred items at once work: Inoreader spends an HTTP round trip per article,
so a page-sized batch could never answer inside one request. The mark still
reaches the app, so the TUI agrees about it as before.

If a mark can't reach the server at all — the laptop went to sleep, the Wi-Fi
dropped, the server was restarted mid-swipe — the page **repairs itself** rather
than swallowing it. Those greyed cards and lowered counts are a state the server
doesn't have, and swiping on only widens the gap. So: one retry a second and a
half later, which is all a dropped packet or a waking phone needs and costs you
nothing; if that fails too, the page reloads. What comes back is what the server
actually has, so reads that never landed show up unread again — a couple of
cards to redo, in exchange for a page you can trust. The fresh page says once,
in passing, why it reloaded.

**Inoreader is drained.** It's the one service that can't page at all: its
"load more" call returns a stale copy of the first page, so the only way to
reach article 51 is to tell it the first fifty are read and ask again. The
sweeper does exactly that, up to 8 rounds a sweep, and the items land in the
cache **unread for you** — read upstream is not read by you. Persisting comes
first and marking second, always: an article Inoreader thinks you've read but
that never reached the cache would be gone for good.

The consequences are worth knowing:

- inoreader.com will show **0 unread** from then on. Your backlog lives in
  `feed.db`, and the terminal and web clients both read it through `tui serve`.
- the standalone `tui inoreader` TUI fetches live, so it will look empty. Bare
  `tui` reads the service backlog instead.
- `tui serve --drain-inoreader=false` turns draining off, at the cost of only ever seeing Inoreader's
  first page. Every other service pages honestly (folo walks a cursor) or has no
  server-side read state at all (x, reddit, douban, and bilibili keep their read
  markers in `feed.db`), and none of them is ever marked read at fetch time.

**x has two of them.** x's home has a Following timeline and a For You one, and
both are swept, cached and served here as sources in their own right: two chips
in the header wearing the same `𝕏`, blue for Following and black for For You.
Each has its own count, its own status light, its own briefing (see
**Summarizing a backlog**) and its own **mark all read**, and their items sit in
the merged feed together like everybody else's.

For You used to be the one chip that was not a backlog: a live scrape run inside
the request that tapped it, kept nowhere, so it could not be counted, summarized
or cleared. A briefing over a firehose is what makes the firehose usable — read
what the batch amounts to, then clear the rest in one tap — so it is a source
like the others now, and the terminal client's old `f` ("continue on x For You")
is gone with the live path: there is nothing to switch to, the items are already
in the feed.

Both timelines share one x session, one plugin (`--tab`) and one read state, so a
tweet you read under either chip is read in x. Overlap is filed once: the
timeline that cached a tweet first keeps it, and the other's sighting of the same
id is dropped rather than becoming a second card of the same post. `?app=xforyou`
is the chip's URL; the old `?x=foryou` still lands on it.

Run one active server for a synced snapshot; if two machines overwrite it, the
last completed fetch wins. SQLite keeps the full feed, blocked history, saved
items, and plugin read markers. The limits apply only to what one web response
sends to a browser.

### Custom plugins

A custom plugin is a source that is one JavaScript file instead of a plugin
compiled into `tui`: it fetches a page and parses it into items, the way an
RSSHub route does. The server reads them from `plugins/` in
the sync directory (`~/.config/tui/plugins` without one), so `--sync-dir
~/Dropbox/tui` loads `~/Dropbox/tui/plugins/*.js`. The file name is the source
name: `forum.js` becomes a `forum` chip, swept, cached, counted, sifted,
summarized and marked read like any other source. Read state lives only in
`feed.db`, since there is nothing upstream to tell.

The folder is read on every page load and sweep, and a parser on every fetch,
so adding or editing one needs no restart: the next sweep picks it up. A
parser that fails to load or fetch still gets a chip, drawn red with the error.
Try one without the server:

```sh
tui custom --sync-dir ~/Dropbox/tui forum   # or: tui custom ./path/to/parser.js
```

A parser is CommonJS. `fetch` returns the items, optionally `async`; `label`,
`color` and `description` are optional and style the chip:

```js
module.exports = {
  label: "frm",
  color: "#2a9d8f",
  fetch() {
    const url = "https://forum.example.com/threads/123";
    const $ = load(get(url, { encoding: "shift_jis" }));  // encoding only if the site misreports it
    const thread = $("h1").text().trim();
    return $("article.post").map((i, el) => {
      const post = $(el);
      return {
        id: post.attr("data-id"),                 // required, and stable across fetches
        html: post.find(".content").html(),       // or body: plain text
        url: `${url}#${post.attr("data-id")}`,
        author: post.find(".author").text(),
        source: thread,
        ts: post.find("time").attr("datetime"),   // a Date, RFC 3339, or epoch ms
      };
    });
  },
};
```

A site that shows nothing to a signed-out browser takes a `login`:

```js
  login: {
    url: "https://forum.example.com/login",  // the page to sign in on
    domain: "example.com",                   // whose cookies to keep
    cookie: "session",                       // the one only a session has
  },
```

The source is then listed under **sign in again** in the settings (see **Signing
in again from the web UI**), and `tui custom --auth forum` does the same from a
terminal. The session is kept in the env file as `CUSTOM_FORUM_COOKIE` and goes
with every `get` to that domain over https, and nowhere else. The script never
sees it. It says the session has run out by calling `signedOut()`, which ends the
fetch and puts the sign-in link in the warning.

What the script can call:

- `get(url, { encoding, headers })` fetches a page as text. The encoding comes
  from the response unless you name one. An error status throws.
- `load(html)` returns a cheerio-style `$`. Selections have `find`, `filter`,
  `closest`, `children`, `parent`, `next`, `prev`, `first`, `last`, `eq`, `is`,
  `hasClass`, `text`, `html`, `attr`, `length`, `toArray`, `each` and `map`
  (which returns a plain array and drops `null` items).
- `signedOut()` ends the fetch and asks for a new login.
- `console.log(...)` writes to the server log.

Item fields match `--json`: `id`, `title`, `body` or `html` (flattened to text,
with its images put on the card), `url`, `author`, `source`, `ts`, `images`,
`video`, `vidsecs`, `poster`, `audio`, `type`, and `quote` for a post inside the
post (`source`, `author`, `url`, `video`, `poster`, `images`, `body` or `html`).
Pictures and clips from weibo load through the server, since its hosts turn away
a browser that is not on a weibo page. A fetch keeps the newest 300. The script has
no filesystem or process access, and the fetch's time limit also stops a
runaway loop.

### Blocking by keyword

Some things you don't want to triage, you want to never see. The header's
**N blocked** link opens a list of exactly that, and the **N keywords** link on
it opens the browser's own modal with the list of words in a textarea, one per
line. Edit, save, done — there is no per-row add and delete, because the list
already is a list.

A sweep screens what it fetched before the cache sees any of it: a post whose
**title** carries one of the words is kept out of `feed_items` and filed in
`blocked_items` instead, so it never becomes backlog you have to clear. Matching
is plain case-insensitive substring anywhere in the title, which is what
"keep posts about X out" means for a Chinese title as much as an English one.
Only the title is read — a post that carries its whole text as its title (an x
post has no headline of its own) is never blocked, and matching a body would
block a great deal more than you asked for.

Saving the list also re-screens the backlog you already have, since a word is
added because of something on the screen right now. Nothing upstream is told
anything: the post stays unread there, and it is simply fetched and filed again
each sweep, deduplicated by app and id.

The blocked list renders as **titles alone** — no body, no player, no stills —
with the keyword that caught each one on its row, so a long list stays
scannable and it's obvious which word is doing too much work. The chips narrow
it the way they narrow the saved list, and nothing on it can be marked read,
because none of it was ever unread. **clear** in the header asks for
confirmation, then deletes the stored blocked history without changing the
keywords that continue screening later sweeps.

### Sifting a backlog

A keyword block is for what you know you never want. **sift**, at the end of the
header, is for the rest: a thousand unread items, most of which are fine and
perhaps two hundred of which are a greeting, a meme, an invite-code thread or a
headline with nothing behind it. Tapping it hands every unread item no run has
judged yet to [TypeSafe](https://typesafe.ai)'s `jev-latest`, one yes/no
question per item — *is this worth the reader's time?* — and files what it says
no to under **skipped** in the header, out of the feed and out of every count.
Anything carrying a video, a short or an episode is left out of the sift
altogether: the model only sees the text around a clip, so those stay in their
chips however thin the caption is.

It runs on TypeSafe rather than on a chat model because of what it is: a few
hundred judgments and no prose anywhere in the answer. That is the difference
that matters — a briefing is one prompt that has to fit in one context window
and is capped at 200 items for the whole feed, while a sift is arithmetic over
however many items the backlog holds. A thousand of them takes about forty
seconds and costs a couple of cents.

One item to a request, each asked on its own. Batching twenty-five to a request
was the obvious saving and it was a false one: Jev reads the state once per
request either way, so a batch shares the reading of twenty-five items rather
than the reading of one, and it pays for that in every answer. Measured against
the same backlog, the drift is not subtle. A two-word 「牛逼啊！」 scored 0.57
among its neighbours and 0.04 alone; a sideloading tutorial 0.30 among them and
0.85 alone; one rung in four moved. Every judgment made alone was the better
one.

The button counts its way through (`400/997`) and the run is the server's, not
the request's: closing the tab does not stop it, and a second tab watching sees
the same numbers. Each batch is recorded as it lands, so a run that dies halfway
has done the half it did and tapping **sift** again picks up exactly where it
stopped. The first failure stops the rest — a key that is wrong is the same
answer for every batch behind it. Needs `TYPESAFE_API_KEY` in the env file; the
button says so if it isn't there.

**Nothing is marked read and nothing is deleted.** The line is drawn at 0.2 —
an item is skipped when the model puts its chance of being worth anything below
that — and it is deliberately low and deliberately not a setting: a sift that
takes something you wanted costs you the item, one that leaves filler in the
feed costs you a scroll, and those are not the same price. Every item a run
reaches keeps its number, the ones it kept as well as the ones it skipped, so a
second run spends nothing asking again about what it has already seen.

Each item is asked about twice, in the same request: a yes/no — *is there
anything in this?* — which is what the cut is drawn on, and a **ladder** — *how
much does this repay opening?* — against three described rungs, **skim**,
**worth a click** and **must read**. Two questions rather than one because they
are different questions. A yes/no returns the probability that the answer is
yes, which separates junk from not-junk beautifully and then saturates: in one
run of a thousand items, ninety distinct values overall but only seven above
0.85, so "best first" by that number alone is a heap of ties broken by the
clock. A ladder with rungs you describe is the primitive built for grading, and
it is the one that found the two items in that backlog worth dropping things
for — one of which the yes/no had put at 0.78, below dozens of 0.90s.

The rungs are **chips**, in the row beside the sources and the content types:
`must read 2 · worth a click 406 · skim 432`. Tapping one is a page of that rung
and nothing else, ordered best to worst within it, which is the shortlist the
whole exercise is for — a dozen items the sift thought highly of are not a
sequence to work through in the order they happened. A rung with nothing on it
is not drawn.

Judging the backlog is only half of it. The header's sort toggle gains a third
order, **✦ best**, which runs the feed by what the sift made of it instead of by
the clock — the ladder leading, the yes/no ordering each rung's own items, and
each card wearing its number so the order explains itself. Items that arrived
after the last run sit on the middle rung rather than sinking to the bottom: a
missing answer is not a low one. The toggle cycles **↑ oldest → ↓ newest → ✦
best**, and the choice sticks in the browser like the other two.

**settings** carries a textarea for what you are following right now — one
subject per line, in your own words: *the Fed's rate path*, *anything about
Zig*, *Japan permanent residency*. It is the opposite of the block list in every
way that matters. A keyword is a string matched against a title, which is the
right tool for "never show me this word" and useless for this, because the posts
that answer a subject rarely name it. The list is not matched against anything:
it goes to the model as what you are after, and a third question is asked of
every item — which of these subjects is this about?

What that catches gets a **for me** chip, first of the loose chips in the row,
and is **never skipped** however little the rest of the sift made of it — you
named the subject yourself, which outranks a model's opinion about whether there
is much in this particular piece of it. **save** only saves: it drops every
match in the backlog, because they were answers about the old list, and the next
sift asks the new list about every item again. The rest of the judgment stays,
so the skipped pile stays skipped until a match pulls something out of it.

That question is a **choice**, not a yes/no, and the difference is the whole
reason it works. Asked as *is this about one of your subjects?* a Cantonese post
about robotaxis in Singapore came back at 0.81 — as sure as the immigration
paperwork it was supposed to be finding — because a yes/no has nothing to weigh
against. Asked as a choice between the subjects and an explicit *none of them*,
the same post is *none* at 1.00. A probability only means something against the
alternatives, and "none" is the alternative that is true nearly every time.

The **skipped** view is where the judgment gets checked, and it is read exactly
the way the feed is read: full cards, the deck, the sort toggle, the chips,
mark-all — and scrolling past one marks it read for real, which is the whole
point. Each card wears the number that put it there (`0.08`), so a run that is
being too keen is visible rather than something you have to take on trust; in
**best** order there it is the borderline ones first, which are the judgments
most likely to have been wrong. It gets no briefing of its own: summarizing what
you have been told to skip is a strange thing to want. When you have seen
enough, **mark all read** clears that pile and nothing else — the feed behind it
is untouched.

The header row that carries all this is four names and no numbers — **unread**,
**saved**, **skipped**, **blocked**, with the one you are on in the accent
colour. The counts live on the chips under it, where there is room for them and
where they already count down as you read; a phone has room for four words and
not for four words and four numbers.

### Pinning a chip

A source you never want to miss anything from can be **pinned**. Pick its chip,
or one of its subcategories (a subreddit, a feed, an x account), and tap **pin
selected chip** at the foot of the filter dialog. A **pinned** chip then gathers
everything unread from every pin, whatever the sift made of it. The same button
unpins.

A subcategory with nothing unread has no chip until you tap **show empty chips**
beside that button, which brings back every one the server has ever fetched
from, to pick or pin. An x account known only from reposts is left out.

The pin changes nothing else: what the sift skipped is still in **skipped** and
still out of **all** and the source's own count, so **pinned** can hold more
than the chips it is made of. **mark all read** there clears the skipped ones
too. Pins live in `feed.db`, so they are the same on every device.

### Fetching a subreddit's comments

The reddit fetch brings in posts. Pick a subreddit's chip and tap **fetch
comments** at the foot of the filter dialog to have the comments on its posts
come in as well, each an item of its own under the same chip, titled 💬 and the
post's title. Its **link** opens the comment with the ones it answers. The sift
judges a comment like anything else, so pin the subreddit to see every one.

Reddit turns away every request for a subreddit's comments as a list, so the
server opens the threads one by one: posts from the last week, hourly for the
first two days and every six hours after that, at most eight a fetch. A comment
can therefore take a while to show up, the more so with several busy subreddits
switched on, and one on an older post, or buried deep in a very large thread, is
missed. If reddit refuses, the comments are left alone for two hours.

### One item, one URL

Every card's footer carries a **link** to that item on a page of its own,
`/item?app=<app>&id=<id>`. It is the same card with the same actions (save,
share, the player, the image toggle, the video **keep**) and no list around it,
which makes it something you can send to somebody, keep in a note, or open in a
tab and come back to after the feed has moved on.

The item is looked for in the backlog cache first, read or unread, so a URL does
not go dead the moment you scroll past the card. Failing that it comes from the
saved list, which is where an item lives on after the cache has pruned it, and
last from what the running server rendered, which covers a card the sweep has
pruned out from under the page it is on. An item none of them has answers
**404** rather than a blank card. `&json=1` returns that one item in the same
shape as the feed's JSON.

Nothing on the page is marked read by being looked at: arriving by URL is not
working through the feed, and a link that quietly emptied a slot of your backlog
would be a poor thing to hand around. Saving from it works as it does anywhere
else, and the header's **unread** link goes back to the feed.

### Summarizing a backlog

Every chip with a backlog carries a ✦ beside it, **all** included. Tapping it
hands that chip's unread items to [pi](https://pi.dev) driving OpenAI's
`gpt-6-luna` at medium thinking — and nothing else happens to your
page: the icon starts spinning and you carry on reading. That is the point of it.
A run takes a minute or two, so waiting on a blank screen for one would be the
worst way to spend it, and several sources can be spinning at once.

The icon is the whole state of the thing. Outline is idle, a turning ring means
it is being written, and **filled in, in the accent colour**, means there is one
waiting. Only the icon changes: an accent border on the chip means that source is
the pick the page is narrowed to, and nothing else gets to say that. A toast tells
you when one lands while you are elsewhere. Tapping a filled icon opens what it
wrote: what the batch is mostly about, then themes as sections, and a list of at
most five worth opening. Every item the briefing names is a link to that item's
own page (see **One item, one URL**), so the summary is a way into the feed
rather than a substitute for it.

Each cited item gets a **row of its own** — a bullet carrying four links is a
row nobody can tell apart — and wears a short label rather than its own URL,
which matters most on x, where a post has no title to borrow.

**summarize in**, in settings, picks the language: English or 中文. It is kept on
the server rather than in the browser, so it is the same setting on your phone
and your desktop — the summaries a fetch writes by itself (see **The summary
chip**) have no page open to ask, and once it lives there it may as well be one
answer for everyone reading. It applies to
the next run, not the ones already written — a briefing is in the language it was
written in — so switching hands the sparkles back to offering a run, and
switching back finds the earlier briefings still where they were kept. Titles,
names and `@handles` are left as they are in either language, since a cited item
renamed in translation is one you cannot find again.

A briefing goes in place of the cards it is of, so opening one from another page
takes you to that source's own page first (`?app=reddit&summary=1`, which is a
URL you can keep; the whole feed's is `?summary=1`). Tapping the icon again puts the cards back exactly as they
were — hidden, not reloaded, so the scroll position, the players and anything
part-expanded all survive the round trip. **again**, in the briefing's header,
spends a fresh run over the backlog as it stands now.

The runs are the server's, not the request's: closing the tab, following a link
or picking another chip does not abandon one, and reopening the feed finds the
icons as it left them. Only one runs at a time however many were asked for —
pi is a subprocess costing minutes and tokens, and a handful racing finishes
no sooner — so a chip may spin for a while waiting its turn. Needs the `pi`
CLI on the host's PATH and logged in; without it the icon says so and goes back
to idle.

Each briefing reads the **whole** backlog behind its chip, oldest first — a summary of
the newest slice would have a hole in it that nothing on the page could tell you
about. There is no item limit; the only bound is a 700-character clip per item,
which keeps one long article from spending the whole prompt, so a prompt grows
with the count and nothing else. A few hundred posts is tens of thousands of
tokens (x at 303 items ≈ 36k, reddit at 380 ≈ 59k). A backlog deep enough to
outrun the model's context fails as a job, carrying whatever pi said about
it, rather than being quietly trimmed to fit.

**all** is the one exception, and the only briefing with a limit: every source's
backlog added together is the widest read the feed can ask for, so it stops at
**200 items**, taken from the end you are reading from — newest first by default,
oldest first if that is how the feed is set. A capped briefing says so in its
header ("200 of 356 unread items"), because one that read part of a backlog and
kept quiet about it is one you would act on as though it had read all of it. A
source's own backlog is still read whole: one service's day is not the sum of
every service's, and it was the sum that needed a bound.

The whole feed's briefing is told to group by **what the items are about rather
than which service they came from** — a section per source would be the chip row
over again — and to say so once when the same story ran in more than one place.

Finished briefings are kept in the tab's `sessionStorage`, so toggling the two
views costs nothing and a reload still finds them — session rather than local
storage because a briefing is about a backlog as it stood, and a backlog is what
changes while a tab is closed. Nothing is marked read by being summarized: being
told what is in a batch is not having read it, and a briefing that emptied the
backlog behind itself would leave you unable to act on what it just told you.

Deciding it read enough is your move, and **mark all read** stays on screen for
it — the one control the briefing does not hide, still under the thumb in the
deck. With a briefing open it clears **exactly what that briefing read** — it
asks first, and says so: "Mark the 200 items this briefing read as read?" That is
narrower than the pick behind it in two ways that matter. The whole feed's
briefing is capped, so the rest of the backlog was never mentioned to you, and
whatever arrived in the sweep since it ran was not in it either. Both are left
unread, which is the only reading of "mark all read" that cannot clear something
you were never told about.

### The summary chip: briefings nobody asked for

The sparkles are for when you want a briefing. The **summary** chip is what
happens without you: a fetch that finds **100 unread items** nothing has
summarized yet hands the next **200** of them to the same model, right behind
the sift, and leaves what came back on the chip. A backlog of fifteen hundred is
eight fetches' worth of summaries — a couple of hours of quarter-hourly sweeps.

The hundred is the floor because a fetch's own handful is not a briefing: a
sweep lands every quarter of an hour, and a summary per sweep is a pile of
one-liners to tap through, more summaries than items on a quiet day. Once the
backlog is caught up the chip stays where it is for a while and then has a
proper day's reading in it. Nothing waits in the dark either way — what is under
the floor is unread, in the feed, and first in line when a run does happen.

Each run takes the **oldest** unread items no summary has read yet, so the pile
works through the backlog from the end that would otherwise never be reached,
and no two summaries cover the same item. The chip counts what is waiting;
picking it shows one summary — the oldest — and nothing else. No cards, no
scrolling past half of it wondering which items you have dealt with.

There are exactly two things to do to one:

- **next** marks every item that summary read as read, and hands you the one
  behind it. Items you have already read in the feed are left alone, and
  anything that arrived after the run was never in it, so nothing is cleared
  that you were not told about. A backlog is emptied by tapping this over and
  over.
- **retry** writes the same batch again, in its place in the pile. "next" would
  move on to items this summary never mentioned; a run the model made a mess of
  wants this one. The summary you are reading stays on screen while it is
  written, and the page comes back by itself with the new one. A fetch's own run
  shares the same worker, so a retry asked for while one is going is refused
  rather than quietly dropped: tap it again when that one lands.

The language is **summarize in**, which is why that setting lives on the server:
these runs happen on a fetch, with no page open to ask. Changing it anywhere
changes it everywhere, and applies to the next run rather than the summaries
already written — **retry** is how you have one of those over again in the
language you have just picked. They queue on the same worker as every other briefing, so a
summary and a source's sparkle never race each other for the model, and they
need the same `pi` CLI; without it the server says so once in its log and the
chip simply stays empty.

Nothing else changes. The items stay unread and in the feed until a **next**
clears them, the chips and counts are what they were, and the sift, the gist
chip and the sparkles all carry on as before.

### When the reading fails

The sift and the summaries both talk to something that can refuse: an API key
that has expired, a model that is overloaded, a `pi` that is no longer on the
PATH. Both of them nearly always run on a fetch, every quarter of an hour, with
nobody in front of them — so a refusal used to reach the log and nowhere else,
and the feature simply looked like it had stopped doing anything.

The last one now says so in a red banner under the header, in the words
whatever refused used. The **×** puts it away, and the next failure brings it
back: the dismissal is against that one failure, not against the banner. A page
that is open picks up a new one within a minute without being reloaded, and a
server restart clears the slate — a reason from before it is about a server
that is no longer running.

### Summarizing a discussion

A Hacker News card carries half its item. "Hacker News: Best" is a stub — the
article's link, its points, a comment count — and "Hacker News: Best Comments" is
one voice out of a room, with no sign of what the room said back. A reddit card
is the same bargain: a title, a link and the first screen of a self post, while
the subreddit's actual verdict is down the page. **gist**, in the footer of those
cards and no others, goes and gets the rest: the comments under a story or a
post, or the replies under a comment, in one call. Hacker News answers from
[Algolia's API](https://hn.algolia.com/api) rather than the official one's
request per comment; reddit answers from `/comments/<id>.json`, the same JSON API
the reddit app reads its timeline with, with your session cookie along for the
private subs and the top 500 comments of a deep thread.

It is the same machinery the source briefings run on, so it behaves the same
way: the tap fires and nothing else, the run is the server's rather than the
request's, and a thread and a backlog queue behind each other rather than racing
for the one pi process. The button says which state it is in — **reading…**
while pi has it, filled in the accent colour once there is one — and a toast
carries the failure if there is one.

The summary lands **under the footer that asked for it, inside the card**, not in
place of the feed: this is about one item, so it belongs with that item. Tapping
the button while it is open asks whether to read the thread again — a page moves
on, and a gist from an hour ago is a gist of an older room; saying no folds the
summary away instead, and tapping again brings it back without spending a second
run. **again**, in its header, spends one without asking. It opens with what the
linked article says, then what the discussion is actually about, then a bullet per
position or correction that carries weight, and closes on whether the thread is
worth reading past the item. No links: the card already links the thread.

Nobody is named. Handles are stripped on the way into the prompt rather than
asked to be left out of the answer, so the summary is about the positions and
not about who held them.

The server fetches the article first and hands the model its text along with the
comments: what the room said back only means something next to what it said back
about, and neither HN feed carries the article. Under a comment, which links
neither a story nor an article, the story it sits in is looked up by id (the
official API, for a title and a link, rather than Algolia answering with the
whole comment tree) and its article is the one fetched. It is best-effort — a
paywall, a PDF, a login wall or a dead host loses the opening paragraph and
nothing else — and a discussion that links itself is not fetched at all: an Ask
HN, a reddit self post, a gallery or a hosted clip is already in the prompt.

A comment nobody answered has no discussion under it, and the button says so
rather than reading the comment back to you. The whole tree goes in — replies at
every depth, each stated with how deep it sits, since who is answering whom is
most of what a thread means — clipped to 700 characters a comment, the same
bargain the backlog briefings strike. A deleted comment is dropped and the
replies under it move up: they are still answering something.

Results are kept per item and per language in the tab's `sessionStorage`, the
language setting applies to the next run as it does everywhere else, and nothing
is marked read by being summarized.

A gist is a minute of somebody else's time, and nothing on the page waits for
it: tap **gist** on three or four cards, carry on reading, and the ones that
came to something collect under a **gist** chip in the filter row. Picking it is
a page of exactly those items with every discussion already open under its card,
so a handful fired off while you were scrolling turns into a short reading list
you go through one after another like any other page of the feed. The chip
counts only what is finished — a run still going has nothing to point at — and
the gists belong to the running server, so a restart empties the chip rather
than offering prose it no longer holds. Reading the pile through leaves the chip
in place, counting what is waiting out of everything gisted (`0/12`), with the
read ones still on its page (the deck opens on the one read last and walks back
from there without marking anything unread; the list has them below anything
unread), so an old gist can be gone back to and its thread asked for **again**.

Sound is the one media preference that is not the page's. The speed you read at
is the same on every card, but whether a thing should be making noise is about
that thing, so **start every player muted** in settings is only the default a
player takes, and a card's own **mute** button overrides it for that card alone
— the next card is silent again. That is the shape the behaviour wants: you
turn the sound on for the one clip worth hearing, not for the rest of the
evening. The default is kept in the browser, and a podcast episode carries the
toggle for the same reason a video does.

### Swipe mode

The same feed can be dealt as a deck instead of scrolled: one card at a time,
centered on the screen, with the rest stacked behind it.

Which of the two you get is **the browser's to choose**, not the server's, and
there's no flag for it. One server serves a phone and a desktop at once and they
don't want the same shape, so a flag could only ever be right about one of them.
The header's **▤ list** / **▭ deck** toggle switches it and the browser
remembers, the way it remembers the feed order (`?deck=1` and `?deck=0` are the
same thing by hand).

A browser that has never said gets **one guess from the device it is**: a coarse
pointer is a thumb, and a thumb wants a card at a time, so a phone opens the
deck and everything else opens the list. One tap settles it either way, for good.
The layout stays server-rendered — a deck card gets a longer text budget than
a listed one, and the clipping is done in Go — so switching is a page load, and
a browser that wants the deck spends one redirect on arriving at a bare URL.

Two controls sit halfway down the screen, at one edge. **&gt;** marks the card
read and deals the next one, and **&lt;** restores the previous card to tui's
unread backlog and walks back to it, as far as the first card, where it goes
dead. The setting behind the unread count, *place deck card controls on left*,
moves the pair to the other edge, and is remembered by that browser. This unread
state is local to tui; it does not ask the source service to reverse a read
already sent there. On a keyboard **→**/**←** do the same two things. Once the
deck is dealt out the controls go away and a note says so; where to go next is
the chip row, which the deck carries above it like the feed does.

Cards get a longer text budget here (one card owns the screen) but stay clipped
to roughly a screenful, so the footer actions — open, save, share, link, image
toggle, video controls, the video **keep** download — are always in reach
(scroll the row itself sideways when they outrun the screen).
Anything past the clip sits behind the same "+N words" toggle.

The muted **tick** in the bottom-right asks for confirmation, then clears the
whole current feed, including items beyond the 20-card window. A long press names
each icon for a browser without hover.
The saved and blocked lists are for looking back over rather than triage, so
they stay scrolling lists whatever the feed is set to, and the toggle isn't
drawn on them.

### macOS firewall vs. source builds

If the macOS firewall is on, other devices can't reach the page even though it
loads fine on localhost: the firewall judges the **listening app** (not
tailscaled), and it silently blocks **unsigned** binaries — on Sequoia without
the old "allow incoming connections?" popup, and allow rules don't stick until
the binary is signed. Go builds are unsigned on Intel Macs (Apple Silicon
ad-hoc signs automatically), so a source-built `./tui` is exactly that.

`make launcher` / `make build` re-sign the binary automatically after every
build (rebuilding wipes the signature). But the firewall remembers your
"Allow" by code signature, and an **ad-hoc** signature (`codesign -s -`) is a
new identity on every build — so each rebuild re-triggers the "accept incoming
network connections?" popup. To answer it once and for all, create a stable
self-signed signing cert (one time, in a regular terminal — keychain prompts
can't appear in non-interactive sessions):

```sh
make signing-cert   # creates "tui-codesign" in the login keychain; approve the trust dialog
make                # first signing use: keychain dialog → Always Allow
make firewall       # register the signed binary with the firewall (asks for sudo)
```

then restart `tui serve` and Allow the popup one last time. From then on every
build signs with the same identity, so the firewall rule keeps matching across
rebuilds. `make launcher` uses the cert automatically whenever it exists and
falls back to ad-hoc signing otherwise; if running `tui serve` from another Mac,
run `make signing-cert` there once too. If the CLI route fails, the GUI
equivalent is Keychain Access → Certificate Assistant → Create a Certificate
(name `tui-codesign`, Self-Signed Root, Code Signing), then Trust → Code
Signing: Always Trust.

## Layout

The main binary contains the feed service, both feed clients, and every app
plugin. `tui serve` runs each logged-in feed plugin's JSON and mark-read
commands behind one SQLite-backed backlog. Bare `tui` renders that backlog by
calling the service API; it never shells out to plugins or opens the database.

Each standalone app keeps its own `Makefile`, `README`, and `.env`, so it can
still build and run independently:

```sh
make x
./tui x
```

Each feed app implements the same normalized JSON and mark-read contract. The
service owns merging, persistence, scheduling, and retries; each app still owns
its source-specific session and API behavior.

See each app's README for its keys, configuration, and cookie-capture details.

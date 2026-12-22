# framecurator

I wanted a photo frame for my photography. I already own an AURA frame, but i wanted
something that would let me reuse some old hardware that i already owned and which 
could pull files directly from my homelab. 

The project here is built using Go. It exposes 2 web uis, one to show the images and 
one to let you select what is being shown. All data is stored in a simple human
readable JSON file

## Why this exists

Most self-hosted photo-frame and gallery apps assume one of two things: either
you upload/import your photos into the app's own library, or the app's slick
frontend runs in a current browser. Neither worked for the situation this was
built for:

- **The photos already live on a NAS**, organised in directories, and should
  stay exactly where they are, ideally mounted in the docker container as ro.
- **The "frame" is an ancient tablet.** In my case - an old iPad mini on iOS 12. 
Originally i was trying to use pigallery2, but the ipads ancient webkit couldnt load the
front end .
- **Curation should be pleasant**, from a real computer — a visual grid of
  thumbnails you click to include, not a config file or a folder you have to
  keep in sync by hand.

framecurator splits the job in two so each half can be exactly as modern (or as
old-browser-safe) as it needs to be:

| Role        | Who uses it            | Frontend style                         |
|-------------|------------------------|----------------------------------------|
| **Curator** | You - on your desktop  | Modern JS — thumbnail grid, click to select |
| **Frame**   | The old tablet         | Deliberately ancient ES5 — no bundle, no build, renders on 2018-era WebKit |

Selection is stored as a tiny flag (`path -> selected`) in one JSON file. The
frame reads only the selected set. Change your selection on the desktop and the
frame picks it up quickly

---

## How it works

```
        read-only                          +--------------------------+
   /photos  (your NAS) ------------------->|                          |
                                           |       framecurator       |
   /data/selection.json  <--------------->|      (one Go binary)     |
        (tiny, writable)                   |                          |
                                           +--------+--------+--------+
                                                    |        |
                                      curator :8080 |        | frame :8081
                                                    v        v
                                           +-------------+ +-------------+
                                           |  Desktop    | |  Old tablet |
                                           |  browser    | |  (photo     |
                                           |  (curate)   | |   frame)    |
                                           +-------------+ +-------------+
```

- The **curator** walks your photo directories on demand, serves thumbnails
  generated on the fly, and lets you toggle each photo's "show in frame" flag.
- The **frame** requests only the selected photos and shows them as a looping,
  crossfading slideshow. It re-polls the selection every 60 seconds.
- The **order** is a shuffle bag: every photo is shown once before any repeats,
  consecutive slides avoid the same folder, and progress survives a page reload.
- Selection is keyed by **file path** (relative to the photo root). Simple and
  transparent; the tradeoff is noted under [Caveats](#caveats).

Photos are **never modified or copied.** The photo root is intended to be
mounted read-only. The only thing framecurator ever writes is
`selection.json`.

---

## Quick start (Docker)

```bash
mkdir -p framecurator/data && cd framecurator
curl -O https://raw.githubusercontent.com/paulchana/framecurator/main/docker-compose.yml.example
# rename docker-compose.yml.example to docker-compose.yml
# edit docker-compose.yml: point the /photos volume at your photo directory
docker compose up -d
```

Then open:

- **Curator (desktop):** `http://YOUR-SERVER:8890/`
- **Frame (tablet):** `http://YOUR-SERVER:8891/`

Example `docker-compose.yml` (One in the root of the repo also [docker-compose.yml](./docker-compose.yml.example)):

```yaml
services:
  framecurator:
    image: ghcr.io/paulchana/framecurator:latest
    container_name: framecurator
    restart: unless-stopped
    volumes:
      # READ-ONLY originals — point this at your photo library.
      - "/path/to/your/Photos:/photos:ro"
      # Writable state — just the tiny selection.json lives here.
      - ./data:/data
    ports:
      - "8890:8080"   # curator (desktop) — keep on your LAN; do not expose
      - "8891:8081"   # frame (tablet)
```

## Quick start (bare binary)

There are no runtime dependencies and no CGO. Grab or build a static binary and
run it:

```bash
CGO_ENABLED=0 go build -o framecurator .

./framecurator \
  -root  "/path/to/your/Photos" \
  -state ./selection.json \
  -curator-addr :8890 \
  -frame-addr   :8891
```

Cross-compile for another machine (e.g. an x86-64 Linux server) from anywhere:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o framecurator .
```

---

## Configuration

### Command-line flags

| Flag             | Default                | Meaning                                   |
|------------------|------------------------|-------------------------------------------|
| `-root`          | `/photos`              | Read-only photo library root              |
| `-state`         | `/data/selection.json` | Writable selection file                   |
| `-curator-addr`  | `:8080`                | Listen address for the curator UI         |
| `-frame-addr`    | `:8081`                | Listen address for the frame UI           |

### Frame URL parameters

Tune the slideshow by adding query params to the frame URL — no rebuild needed:

| Param      | Default   | Meaning                                                    |
|------------|-----------|------------------------------------------------------------|
| `seconds`  | `120`     | Seconds each photo is shown                                |
| `fade`     | `1.6`     | Crossfade duration in seconds                              |
| `fit`      | `contain` | `contain` = whole photo, letterboxed; `cover` = fill+crop  |
| `s`        | `2160`    | Max long-edge pixels the frame requests (downscale cap)    |

Example:

```
http://YOUR-SERVER:8891/?seconds=90&fade=2.5&fit=cover
```

---

## Setting up the tablet as a frame

General steps (wording varies by device/OS):

1. Open the frame URL in the browser.
2. Add it to the home screen so it launches full-screen without browser chrome.
3. Set the display to never auto-lock, and keep the tablet on its charger.
4. Turn off auto-brightness so the screen doesn't dim in a dark room.
5. Lock the device into the single app (e.g. **Guided Access** on iOS) so a
   stray tap can't exit the slideshow.

### iOS 12 notes (the original target)

- **Add to Home Screen** launches chromeless full-screen thanks to the built-in
  `apple-mobile-web-app-capable` meta tag. If you'd added the icon before a
  page update, delete it, reload the URL in Safari, then re-add — iOS caches
  the old page aggressively.
- The **status bar (clock/battery) cannot be fully hidden** for a home-screen
  web app on iOS 12. The page fills the screen underneath it, so with
  `fit=cover` the photo runs edge to edge and the clock simply overlays it.
- **Auto-Lock -> Never** (Settings -> Display & Brightness) is the reliable way
  to keep the screen on. The page also includes a best-effort wake-lock trick
  (a muted, looping 1px video) as a backstop, but Auto-Lock=Never plus mains
  power is what you should rely on.
- **Auto-Brightness** on iOS 12 lives under Settings -> General -> Accessibility
  -> Display Accommodations.

---

## HTTP API

Small and stable (enough, _but i make no promises!!_) to build against if you want your own frontend.

### Curator server

| Method | Path                  | Purpose                                             |
|--------|-----------------------|-----------------------------------------------------|
| GET    | `/api/list?dir=<rel>` | List a directory: subfolders + images, with each image's selected state |
| POST   | `/api/toggle?rel=<rel>&on=<0\|1>` | Set/clear a photo's "show in frame" flag |
| GET    | `/thumb?rel=<rel>&s=<px>` | On-the-fly thumbnail (default 320px long edge) |
| GET    | `/img?rel=<rel>&s=<px>`   | Downscaled image (default 2160px; `s=0` = original bytes) |
| GET    | `/api/frame-list`     | The currently-selected images (also on frame server) |
| GET    | `/`                   | The curator web UI                                  |

### Frame server

| Method | Path              | Purpose                                  |
|--------|-------------------|------------------------------------------|
| GET    | `/api/frame-list` | JSON list of selected images             |
| GET    | `/img?rel=<rel>&s=<px>` | Downscaled image for display        |
| GET    | `/healthz`        | Returns `ok` (for uptime monitoring)     |
| GET    | `/`               | The frame web UI                         |

All `rel` values are paths relative to the photo root, using forward slashes.
Path traversal outside the root is rejected.

---

## Design notes

- **Two frontends, on purpose.** The whole reason this exists is that one
  responsive app can't be both modern-and-nice on a desktop and reliable on a
  decade-old browser. The frame page is ES5 — no framework, no
  build step, no transpilation — so it renders on very old WebKit. The curator
  page is free to use modern JS because it only ever runs on your computer.
- **No database.** A single JSON file with a mutex, written atomically is plenty and 
keeps the whole thing dependency-free and portable.
- **No CGO, pure standard library.** Including the image decoding/scaling. That generates a 
~5 MB static binary that cross-compiles to anything Go targets and
  runs in a `scratch` container.
- **Thumbnails are generated per request, uncached, by design** — you browse by
  directory, so only the folder you're looking at is ever thumbnailed. See
  Caveats if you have folders of very large originals.

---

## Caveats

- **Selection is keyed by path.** If you move or rename a selected file, its
  flag is orphaned and the photo silently drops from the frame (the feed filters
  to files that still exist, so it never breaks the slideshow — you just
  re-select it in its new location).
- **Supported formats: JPEG, PNG, GIF.** No WebP — the Go standard library has
  no WebP decoder, and staying dependency-free was the priority.
- **No authentication.** framecurator has no login of its own. Keep the curator
  port on your LAN, and put anything you expose behind your own reverse proxy /
  VPN / auth layer. Don't put either port directly on the public internet.
- **Thumbnails aren't cached.** Fine for browsing normal directories; if a
  folder of huge originals feels slow to grid, that's the cost of the no-cache
  design.
- **The wake-lock trick is best-effort** on old browsers. Use your OS's
  never-sleep setting as the real mechanism.

---

## Building from source

Requires Go 1.22+.

```bash
go build -o framecurator .          # local
CGO_ENABLED=0 go build -o framecurator .   # static, no CGO

# static Linux x86-64 build from any OS:
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o framecurator .
```

The entire program is a single `main.go` with the two web UIs embedded as
string constants. No code generation, no asset pipeline.

---

## License

MIT. See [LICENSE](LICENSE).

## Contributing

Issues and pull requests welcome. This started as a one-person weekend project
to breathe life into an old tablet; if it's useful to you, that's a bonus.
Please keep the frame page dependency-free and old-browser-safe — that
constraint is the point of the project, not an accident.

## 3d Print files

If you also have an old ipad mini ive put some 3mf files in the `3d` folder that will
let you easily print a passable looking frame. Its not perfect, but it works for me for
the moment
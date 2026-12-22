package main

import (
	"encoding/json"
	"flag"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	photoRoot string
	stateFile string
	curAddr   string
	frameAddr string
)

var imageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": false,
}

type store struct {
	mu       sync.RWMutex
	file     string
	Selected map[string]bool
}

func newStore(file string) *store {
	s := &store{file: file, Selected: map[string]bool{}}
	s.load()
	return s
}

func (s *store) load() {
	b, err := os.ReadFile(s.file)
	if err != nil {
		return
	}
	m := map[string]bool{}
	if err := json.Unmarshal(b, &m); err != nil {
		log.Printf("warning: could not parse %s: %v (starting empty)", s.file, err)
		return
	}
	s.Selected = m
}

func (s *store) persist() error {

	tmp := s.file + ".tmp"
	b, err := json.MarshalIndent(s.Selected, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

func (s *store) isSelected(rel string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Selected[rel]
}

func (s *store) set(rel string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.Selected[rel] = true
	} else {
		delete(s.Selected, rel)
	}
	return s.persist()
}

func (s *store) list() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.Selected))
	for k, v := range s.Selected {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

var st *store

func resolveRel(rel string) (string, bool) {
	rel = strings.TrimPrefix(rel, "/")
	clean := filepath.Clean("/" + filepath.FromSlash(rel))
	abs := filepath.Join(photoRoot, clean)

	rp, err := filepath.Rel(photoRoot, abs)
	if err != nil || strings.HasPrefix(rp, "..") {
		return "", false
	}
	return abs, true
}

func isImage(name string) bool {
	return imageExts[strings.ToLower(filepath.Ext(name))]
}

type entry struct {
	Name     string `json:"name"`
	Rel      string `json:"rel"`
	IsDir    bool   `json:"is_dir"`
	Selected bool   `json:"selected"`
}

func handleList(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("dir")
	abs, ok := resolveRel(rel)
	if !ok {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	fis, err := os.ReadDir(abs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	var dirs, imgs []entry
	for _, fi := range fis {
		name := fi.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := path.Join(rel, name)
		if fi.IsDir() {
			dirs = append(dirs, entry{Name: name, Rel: childRel, IsDir: true})
		} else if isImage(name) {
			imgs = append(imgs, entry{
				Name: name, Rel: childRel, IsDir: false,
				Selected: st.isSelected(childRel),
			})
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	sort.Slice(imgs, func(i, j int) bool { return strings.ToLower(imgs[i].Name) < strings.ToLower(imgs[j].Name) })

	resp := struct {
		Dir     string  `json:"dir"`
		Parent  string  `json:"parent"`
		Entries []entry `json:"entries"`
	}{Dir: rel, Parent: parentOf(rel), Entries: append(dirs, imgs...)}

	writeJSON(w, resp)
}

func parentOf(rel string) string {
	if rel == "" {
		return ""
	}
	p := path.Dir(rel)
	if p == "." {
		return ""
	}
	return p
}

func handleToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	rel := r.URL.Query().Get("rel")
	abs, ok := resolveRel(rel)
	if !ok {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}

	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() || !isImage(abs) {
		http.Error(w, "not an image", http.StatusBadRequest)
		return
	}
	on := r.URL.Query().Get("on") == "1"
	if err := st.set(rel, on); err != nil {
		http.Error(w, "save failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"rel": rel, "selected": on})
}

func serveImage(w http.ResponseWriter, r *http.Request, rel string, maxDim int) {
	abs, ok := resolveRel(rel)
	if !ok {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		log.Printf("image open failed: %v", err)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close()

	if maxDim <= 0 {

		if isImage(abs) {
			http.ServeContent(w, r, filepath.Base(abs), time.Time{}, f)
		} else {
			http.Error(w, "not an image", http.StatusBadRequest)
		}
		return
	}

	img, _, err := image.Decode(f)
	if err != nil {
		log.Printf("image decode failed: %s: %v", rel, err)
		http.Error(w, "decode failed", http.StatusUnsupportedMediaType)
		return
	}
	thumb := scaleMax(img, maxDim)
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_ = jpeg.Encode(w, thumb, &jpeg.Options{Quality: 82})
}

func handleThumb(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("rel")
	size := 320
	if s := r.URL.Query().Get("s"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 16 && n <= 4096 {
			size = n
		}
	}
	serveImage(w, r, rel, size)
}

func handleFull(w http.ResponseWriter, r *http.Request) {
	rel := r.URL.Query().Get("rel")

	max := 2160
	if s := r.URL.Query().Get("s"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 && n <= 8192 {
			max = n
		}
	}
	serveImage(w, r, rel, max)
}

type dimEntry struct {
	mtime int64
	w, h  int
}

var (
	dimMu    sync.RWMutex
	dimCache = map[string]dimEntry{}
)

func imageDims(abs string) (int, int, bool) {
	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() {
		return 0, 0, false
	}
	mt := fi.ModTime().UnixNano()

	dimMu.RLock()
	e, ok := dimCache[abs]
	dimMu.RUnlock()
	if ok && e.mtime == mt {
		return e.w, e.h, true
	}

	f, err := os.Open(abs)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0, false
	}

	dimMu.Lock()
	dimCache[abs] = dimEntry{mtime: mt, w: cfg.Width, h: cfg.Height}
	dimMu.Unlock()
	return cfg.Width, cfg.Height, true
}

type frameItem struct {
	Rel string `json:"rel"`
	W   int    `json:"w"`
	H   int    `json:"h"`

	Orient string `json:"orient"`
}

func handleFrameList(w http.ResponseWriter, r *http.Request) {

	sel := st.list()
	imgs := make([]string, 0, len(sel))
	items := make([]frameItem, 0, len(sel))
	for _, rel := range sel {
		abs, ok := resolveRel(rel)
		if !ok {
			continue
		}
		fi, err := os.Stat(abs)
		if err != nil || fi.IsDir() {
			continue
		}
		imgs = append(imgs, rel)
		it := frameItem{Rel: rel, Orient: "landscape"}
		if wdt, hgt, ok := imageDims(abs); ok {
			it.W, it.H = wdt, hgt
			if hgt > wdt {
				it.Orient = "portrait"
			}
		}
		items = append(items, it)
	}
	writeJSON(w, map[string]any{"images": imgs, "items": items})
}

func scaleMax(src image.Image, max int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= max && sh <= max {
		return src
	}
	var dw, dh int
	if sw >= sh {
		dw = max
		dh = int(float64(sh) * float64(max) / float64(sw))
	} else {
		dh = max
		dw = int(float64(sw) * float64(max) / float64(sh))
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))

	xr := float64(sw) / float64(dw)
	yr := float64(sh) / float64(dh)
	for y := 0; y < dh; y++ {
		sy0 := int(float64(y) * yr)
		sy1 := int(float64(y+1) * yr)
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < dw; x++ {
			sx0 := int(float64(x) * xr)
			sx1 := int(float64(x+1) * xr)
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var rs, gs, bs, as, n uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, bl, a := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					rs += uint64(r)
					gs += uint64(g)
					bs += uint64(bl)
					as += uint64(a)
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			dst.Set(x, y, colorRGBA{uint16(rs / n), uint16(gs / n), uint16(bs / n), uint16(as / n)})
		}
	}
	return dst
}

type colorRGBA struct{ r, g, b, a uint16 }

func (c colorRGBA) RGBA() (r, g, b, a uint32) {
	return uint32(c.r), uint32(c.g), uint32(c.b), uint32(c.a)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func writeString(w http.ResponseWriter, ct, body string) {
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, body)
}

func curatorMux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("/api/list", handleList)
	m.HandleFunc("/api/toggle", handleToggle)
	m.HandleFunc("/thumb", handleThumb)
	m.HandleFunc("/img", handleFull)
	m.HandleFunc("/api/frame-list", handleFrameList)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		writeString(w, "text/html; charset=utf-8", curatorHTML)
	})
	return m
}

func frameMux() *http.ServeMux {
	m := http.NewServeMux()
	m.HandleFunc("/api/frame-list", handleFrameList)
	m.HandleFunc("/img", handleFull)
	m.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		writeString(w, "text/html; charset=utf-8", frameHTML)
	})
	return m
}

func main() {
	flag.StringVar(&photoRoot, "root", "/photos", "read-only photos root directory")
	flag.StringVar(&stateFile, "state", "/data/selection.json", "writable selection state file")
	flag.StringVar(&curAddr, "curator-addr", ":8080", "curator (desktop) listen address")
	flag.StringVar(&frameAddr, "frame-addr", ":8081", "frame (iPad) listen address")
	flag.Parse()

	var err error
	photoRoot, err = filepath.Abs(photoRoot)
	if err != nil {
		log.Fatal(err)
	}
	if fi, err := os.Stat(photoRoot); err != nil || !fi.IsDir() {
		log.Fatalf("photo root %q is not a directory: %v", photoRoot, err)
	}

	if err := os.MkdirAll(filepath.Dir(stateFile), 0755); err != nil {
		log.Fatalf("cannot create state dir: %v", err)
	}
	st = newStore(stateFile)
	log.Printf("root=%s state=%s (%d selected)", photoRoot, stateFile, len(st.list()))

	go func() {
		log.Printf("curator UI  on %s", curAddr)
		log.Fatal(http.ListenAndServe(curAddr, curatorMux()))
	}()
	log.Printf("frame UI    on %s", frameAddr)
	log.Fatal(http.ListenAndServe(frameAddr, frameMux()))
}

const curatorHTML = `<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Frame Curator</title>
<style>
  :root { --bg:#111418; --fg:#e8eaed; --mut:#8a9099; --sel:#e0b341; --card:#1b1f26; --line:#272c34; }
  * { box-sizing:border-box; }
  body { margin:0; background:var(--bg); color:var(--fg); font:14px/1.4 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif; }
  header { position:sticky; top:0; z-index:5; background:var(--bg); border-bottom:1px solid var(--line); padding:12px 16px; display:flex; gap:14px; align-items:center; }
  header .crumbs { flex:1; color:var(--mut); font-size:13px; word-break:break-all; }
  header .crumbs a { color:var(--fg); text-decoration:none; }
  header .crumbs a:hover { text-decoration:underline; }
  .count { color:var(--sel); font-weight:600; }
  main { padding:16px; }
  .grid { display:grid; grid-template-columns:repeat(auto-fill,minmax(180px,1fr)); gap:12px; }
  .cell { background:var(--card); border:1px solid var(--line); border-radius:8px; overflow:hidden; cursor:pointer; position:relative; }
  .cell.dir { display:flex; align-items:center; gap:10px; padding:16px; }
  .cell.dir .ic { font-size:22px; }
  .cell.dir:hover { border-color:var(--mut); }
  .cell.img { aspect-ratio:1/1; }
  .cell.img img { width:100%; height:100%; object-fit:cover; display:block; }
  .cell.img.selected { outline:3px solid var(--sel); outline-offset:-3px; }
  .cell.img .badge { position:absolute; top:8px; right:8px; width:26px; height:26px; border-radius:50%;
       background:rgba(0,0,0,.55); color:#fff; display:flex; align-items:center; justify-content:center; font-size:15px; }
  .cell.img.selected .badge { background:var(--sel); color:#111; }
  .name { position:absolute; bottom:0; left:0; right:0; padding:6px 8px; font-size:11px;
       background:linear-gradient(transparent,rgba(0,0,0,.75)); color:#fff; white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }
  .empty { color:var(--mut); padding:40px; text-align:center; }
</style></head>
<body>
<header>
  <div class="crumbs" id="crumbs"></div>
  <div>Selected: <span class="count" id="count">0</span></div>
</header>
<main><div class="grid" id="grid"></div></main>
<script>
const grid = document.getElementById('grid');
const crumbs = document.getElementById('crumbs');
const countEl = document.getElementById('count');
let curDir = '';

async function refreshCount() {
  const r = await fetch('/api/frame-list');
  const j = await r.json();
  countEl.textContent = (j.images || []).length;
}

function renderCrumbs(dir) {
  const parts = dir ? dir.split('/') : [];
  let acc = '';
  const links = ['<a href="#" data-dir="">root</a>'];
  for (const p of parts) {
    acc = acc ? acc + '/' + p : p;
    links.push('<a href="#" data-dir="' + acc.replace(/"/g,'&quot;') + '">' + p + '</a>');
  }
  crumbs.innerHTML = links.join(' / ');
  crumbs.querySelectorAll('a').forEach(a =>
    a.addEventListener('click', e => { e.preventDefault(); load(a.dataset.dir); }));
}

async function load(dir) {
  curDir = dir;
  renderCrumbs(dir);
  const r = await fetch('/api/list?dir=' + encodeURIComponent(dir));
  if (!r.ok) { grid.innerHTML = '<div class="empty">Cannot read directory.</div>'; return; }
  const j = await r.json();
  grid.innerHTML = '';
  if (!j.entries.length) { grid.innerHTML = '<div class="empty">Empty.</div>'; return; }
  for (const e of j.entries) {
    if (e.is_dir) {
      const c = document.createElement('div');
      c.className = 'cell dir';
      c.innerHTML = '<span class="ic">📁</span><span>' + escapeHtml(e.name) + '</span>';
      c.addEventListener('click', () => load(e.rel));
      grid.appendChild(c);
    } else {
      const c = document.createElement('div');
      c.className = 'cell img' + (e.selected ? ' selected' : '');
      c.innerHTML =
        '<img loading="lazy" src="/thumb?s=360&rel=' + encodeURIComponent(e.rel) + '">' +
        '<div class="badge">' + (e.selected ? '✓' : '+') + '</div>' +
        '<div class="name">' + escapeHtml(e.name) + '</div>';
      c.addEventListener('click', () => toggle(e, c));
      grid.appendChild(c);
    }
  }
}

async function toggle(e, cell) {
  const nowOn = !cell.classList.contains('selected');
  const r = await fetch('/api/toggle?on=' + (nowOn ? '1' : '0') + '&rel=' + encodeURIComponent(e.rel), { method:'POST' });
  if (!r.ok) { alert('Toggle failed'); return; }
  cell.classList.toggle('selected', nowOn);
  cell.querySelector('.badge').textContent = nowOn ? '✓' : '+';
  refreshCount();
}

function escapeHtml(s){return s.replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));}

load('');
refreshCount();
</script>
</body></html>`

const frameHTML = `<!DOCTYPE html>
<html><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no, viewport-fit=cover">
<meta name="apple-mobile-web-app-capable" content="yes">
<meta name="apple-mobile-web-app-status-bar-style" content="black-translucent">
<meta name="mobile-web-app-capable" content="yes">
<title>Frame</title>
<style>
  html,body{margin:0;padding:0;height:100%;width:100%;background:#000;overflow:hidden;
    -webkit-touch-callout:none;-webkit-user-select:none;}
  #base{position:fixed;top:0;left:0;right:0;bottom:0;background:#000;z-index:0;}
  .layer{position:fixed;top:0;left:0;right:0;bottom:0;z-index:1;
    display:-webkit-box;display:-webkit-flex;display:flex;
    -webkit-box-align:center;-webkit-align-items:stretch;align-items:stretch;
    background:#000;
    opacity:0;-webkit-transition:opacity 1.6s ease-in-out;transition:opacity 1.6s ease-in-out;}
  .layer.show{opacity:1;}
  /* a cell holds one image, letterboxed (contain) within its box */
  .cell{-webkit-box-flex:1;-webkit-flex:1 1 0;flex:1 1 0;
    background-color:#000;background-position:center center;
    background-repeat:no-repeat;background-size:contain;height:100%;}
  /* gap between two paired portraits */
  .cell.left{margin-right:var(--gap);}
  #msg{position:fixed;top:50%;left:0;width:100%;text-align:center;color:#555;
    font-family:-apple-system,Helvetica,sans-serif;font-size:16px;
    -webkit-transform:translateY(-50%);transform:translateY(-50%);z-index:5;}
</style></head>
<body>
<div id="base"></div>
<div id="a" class="layer"></div>
<div id="b" class="layer"></div>
<div id="msg">Loading&hellip;</div>
<script>
/* ---- config via URL: ?seconds=240&fade=1.6&fit=contain&gap=8 ---- */
function qp(k,d){var m=new RegExp('[?&]'+k+'=([^&]*)').exec(location.search);return m?decodeURIComponent(m[1]):d;}
var INTERVAL=parseInt(qp('seconds','240'),10)||240;
var FADE=parseFloat(qp('fade','1.6'))||1.6;
var FIT=qp('fit','contain');           /* how each cell fills: contain|cover */
var MAXDIM=qp('s','2160');
var GAP=qp('gap','4');                  /* px gap between paired portraits */
var PAIR=(qp('pair','1')!=='0');        /* set ?pair=0 to disable pairing */

var layers=[document.getElementById('a'),document.getElementById('b')];
var front=0;var msg=document.getElementById('msg');
var i2;
for(i2=0;i2<2;i2++){
  layers[i2].style.webkitTransitionDuration=FADE+'s';
  layers[i2].style.transitionDuration=FADE+'s';
}
document.body.style.setProperty('--gap',GAP+'px');

/* rAF with setTimeout fallback for old WebKit */
var requestAnimFrame=(window.requestAnimationFrame||window.webkitRequestAnimationFrame||
  function(cb){return setTimeout(cb,16);});

function imgURL(rel){return '/img?s='+encodeURIComponent(MAXDIM)+'&rel='+encodeURIComponent(rel).replace(/'/g,'%27');}

/* ---- data ---- */
var items=[];           /* current selection: [{rel,orient,...}] */
var LIST_TIMEOUT=30000; /* ms before a list request counts as failed */
var IMG_TIMEOUT=60000;  /* ms before a slide's images count as failed */
var RETRY=15000;        /* ms before retrying when nothing could be shown */
var FAIL_COOLDOWN=600000; /* ms to leave a photo alone after it fails */

/* cb(items) on success, cb(null) on ANY failure. Always called exactly once:
   the polling loop depends on it to keep going after a network drop. */
function fetchList(cb){
  var x=new XMLHttpRequest(),finished=false,guard;
  function finish(v){
    if(finished){return;}
    finished=true;clearTimeout(guard);cb(v);
  }
  guard=setTimeout(function(){finish(null);try{x.abort();}catch(e){}},LIST_TIMEOUT);
  x.onreadystatechange=function(){
    if(x.readyState!==4){return;}
    if(x.status!==200){finish(null);return;}
    var d;try{d=JSON.parse(x.responseText);}catch(e){finish(null);return;}
    /* prefer items[] (has orientation); fall back to images[] as singles */
    var it=d.items;
    if(!it){
      it=[];var im=d.images||[];var k;
      for(k=0;k<im.length;k++){it.push({rel:im[k],orient:'landscape'});}
    }
    finish(it);
  };
  try{x.open('GET','/api/frame-list',true);x.send();}catch(e){finish(null);}
}

/* ---- choosing photos ----
   A "shuffle bag": every photo is shown once before any repeats. Progress is
   kept in localStorage so a page reload carries on instead of starting again. */
var STORE='framecurator.bag.v1';
var seen={};            /* rel -> 1 for photos already shown this cycle */
var recent=[];          /* last photos shown, oldest first */
var failed={};          /* rel -> time it last failed to load */
var RECENT_MAX=40;

function has(o,k){return Object.prototype.hasOwnProperty.call(o,k);}

function loadBag(){
  try{
    var d=JSON.parse(localStorage.getItem(STORE)),i;
    if(!d||!d.seen||!d.recent){return;}
    for(i=0;i<d.seen.length;i++){seen[d.seen[i]]=1;}
    recent=d.recent.slice(-RECENT_MAX);
  }catch(e){}
}
function saveBag(){
  try{
    var s=[],i;
    for(i=0;i<items.length;i++){if(has(seen,items[i].rel)){s.push(items[i].rel);}}
    localStorage.setItem(STORE,JSON.stringify({seen:s,recent:recent}));
  }catch(e){}
}

function folderOf(rel){var i=rel.lastIndexOf('/');return i<0?'':rel.substring(0,i);}
function isPortrait(it){return PAIR&&it.orient==='portrait';}

/* random pick; portraits count half because each slide uses two of them,
   which keeps the portrait/landscape mix even through the whole cycle */
function pickWeighted(list){
  var total=0,i,r;
  for(i=0;i<list.length;i++){total+=isPortrait(list[i])?0.5:1;}
  r=Math.random()*total;
  for(i=0;i<list.length;i++){
    r-=isPortrait(list[i])?0.5:1;
    if(r<0){return list[i];}
  }
  return list[list.length-1];
}

/* prefer photos from a different folder than the last slide */
function avoidLastFolder(list){
  if(recent.length===0){return list;}
  var last=folderOf(recent[recent.length-1]),out=[],i;
  for(i=0;i<list.length;i++){if(folderOf(list[i].rel)!==last){out.push(list[i]);}}
  return out.length?out:list;
}

function unseen(list){
  var out=[],i;
  for(i=0;i<list.length;i++){if(!has(seen,list[i].rel)){out.push(list[i]);}}
  return out;
}

/* choose the next slide: {rels:[rel]} or {rels:[rel,rel]}; null if none */
function nextSlide(){
  var now=new Date().getTime(),ok=[],i,rel;
  for(i=0;i<items.length;i++){
    rel=items[i].rel;
    if(!has(failed,rel)||now-failed[rel]>FAIL_COOLDOWN){ok.push(items[i]);}
  }
  if(ok.length===0){failed={};return null;}

  var pool=unseen(ok);
  if(pool.length===0){seen={};pool=ok;}   /* everything shown: new cycle */

  /* hold back the most recent photos, so the end of one cycle doesn't
     repeat at the start of the next */
  var hold={},n=Math.min(RECENT_MAX,Math.floor(ok.length/2)),fresh=[];
  for(i=Math.max(0,recent.length-n);i<recent.length;i++){hold[recent[i]]=1;}
  for(i=0;i<pool.length;i++){if(!has(hold,pool[i].rel)){fresh.push(pool[i]);}}
  if(fresh.length){pool=fresh;}

  var first=pickWeighted(avoidLastFolder(pool));
  if(!isPortrait(first)){return {rels:[first.rel]};}
  var mates=[];
  for(i=0;i<pool.length;i++){
    if(pool[i].rel!==first.rel&&isPortrait(pool[i])){mates.push(pool[i]);}
  }
  if(mates.length===0){return {rels:[first.rel]};}
  return {rels:[first.rel,mates[Math.floor(Math.random()*mates.length)].rel]};
}

/* a random photo that has already loaded since the page opened, not the one
   on screen now. Keeps the frame moving when many photos are failing. */
var loaded={};
function knownGoodSlide(){
  var last=recent.length?recent[recent.length-1]:'',c=[],i,rel;
  for(i=0;i<items.length;i++){
    rel=items[i].rel;
    if(has(loaded,rel)&&rel!==last){c.push(rel);}
  }
  return c.length?{rels:[c[Math.floor(Math.random()*c.length)]]}:null;
}

function markShown(slide){
  var i;
  for(i=0;i<slide.rels.length;i++){loaded[slide.rels[i]]=1;}
  for(i=0;i<slide.rels.length;i++){seen[slide.rels[i]]=1;recent.push(slide.rels[i]);}
  recent=recent.slice(-RECENT_MAX);
  saveBag();
}

/* ---- rendering ---- */

/* render a slide's images into a layer as 1 or 2 cells */
function renderSlide(layer,slide){
  var html='';
  if(slide.rels.length===2){
    html='<div class="cell left" style="background-image:url(\''+imgURL(slide.rels[0])+'\');background-size:'+FIT+'"></div>'+
         '<div class="cell" style="background-image:url(\''+imgURL(slide.rels[1])+'\');background-size:'+FIT+'"></div>';
  }else{
    html='<div class="cell" style="background-image:url(\''+imgURL(slide.rels[0])+'\');background-size:'+FIT+'"></div>';
  }
  layer.innerHTML=html;
}

/* preload ALL images in a slide. cb(true) only if every one loads; cb(false)
   on an error or timeout. Always called exactly once. */
function preloadSlide(slide,cb){
  var need=slide.rels.length,done=0,finished=false,i,guard;
  function finish(ok){
    if(finished){return;}
    finished=true;clearTimeout(guard);cb(ok);
  }
  function load(rel){
    var im=new Image();
    im.onload=function(){done++;if(done===need){finish(true);}};
    im.onerror=function(){
      if(!finished){failed[rel]=new Date().getTime();}
      finish(false);
    };
    im.src=imgURL(rel);
  }
  guard=setTimeout(function(){
    var k,t=new Date().getTime();
    for(k=0;k<need;k++){failed[slide.rels[k]]=t;}
    finish(false);
  },IMG_TIMEOUT);
  for(i=0;i<need;i++){load(slide.rels[i]);}
}

function show(slide){
  var back=1-front;
  var bl=layers[back];
  var fl=layers[front];
  /* incoming layer ALWAYS on top of outgoing, regardless of DOM order
     (fixes old-WebKit compositing where B->A left A underneath B). */
  fl.style.zIndex='1';
  bl.style.zIndex='2';
  /* render into the hidden layer (opacity 0) */
  renderSlide(bl,slide);
  var _flush=bl.offsetHeight;   /* commit layout */
  /* Wait TWO animation frames before fading in. One frame lets the DOM/layout
     commit; the second guarantees both cell backgrounds have actually painted
     while the layer is still invisible — so a pair reveals together instead of
     the second image popping in a frame late. */
  requestAnimFrame(function(){
    requestAnimFrame(function(){
      bl.className='layer show';
      fl.className='layer';
      front=back;
    });
  });
}

/* ---- sequencing ---- */
var slideTimer=null;   /* single outstanding timer */
var ticking=false;     /* re-entry guard */

function scheduleNext(ms){
  if(slideTimer!==null){clearTimeout(slideTimer);}
  slideTimer=setTimeout(runTick,ms);
}

function runTick(){
  if(ticking){return;}
  ticking=true;
  attempt(5);
}

/* Try a few photos, the last of them one known to load. If none load, wait a
   little rather than hammering the server. */
function attempt(triesLeft){
  var slide=null;
  if(triesLeft===1){slide=knownGoodSlide();}
  if(slide===null&&triesLeft>0){slide=nextSlide();}
  if(slide===null){ticking=false;scheduleNext(RETRY);return;}
  preloadSlide(slide,function(ok){
    if(!ok){attempt(triesLeft-1);return;}
    msg.style.display='none';
    show(slide);
    markShown(slide);
    ticking=false;
    scheduleNext(INTERVAL*1000);
  });
}

/* Re-read the selection every 60s, forever. Changes apply from the next
   slide; a failed poll keeps the current list and simply tries again. */
var started=false;
function poll(){
  fetchList(function(raw){
    if(raw!==null){items=raw;}
    if(!started){
      if(items.length>0){started=true;runTick();}
      else{msg.innerHTML=(raw===null)?'Waiting for server&hellip;':'No photos selected for the frame yet.';}
    }
    setTimeout(poll,started?60000:RETRY);
  });
}

function keepAwake(){try{
  var v=document.createElement('video');
  v.setAttribute('playsinline','');v.setAttribute('webkit-playsinline','');
  v.muted=true;v.loop=true;v.width=1;v.height=1;
  v.style.position='absolute';v.style.opacity='0';v.style.pointerEvents='none';
  v.src='data:video/mp4;base64,AAAAHGZ0eXBpc29tAAACAGlzb21pc28ybXA0MQAAAAhmcmVlAAAAA21kYXQAAAGzABAHAAABthADAowdbb9/AAAC6W1vb3YAAABsbXZoZAAAAAAAAAAAAAAAAAAAA+gAAAAAAAEAAAEAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAQAAAAAAAAAAAAAAAAAAQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAAJXAAABAAAAAAABAAAAAAAAAAAAAAAAAAAAAA';
  document.body.appendChild(v);var p=v.play();if(p&&p['catch']){p['catch'](function(){});}
}catch(e){}}

keepAwake();
loadBag();
poll();
</script>
</body></html>`

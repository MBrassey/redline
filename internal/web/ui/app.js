"use strict";
const $ = (id) => document.getElementById(id);
const store = {
  get(k, d) { try { const v = localStorage.getItem("redline." + k); return v === null ? d : JSON.parse(v); } catch { return d; } },
  set(k, v) { try { localStorage.setItem("redline." + k, JSON.stringify(v)); } catch {} },
};

// Tabs and display modes
function show(t) {
  document.querySelectorAll("nav button").forEach((b) => b.setAttribute("aria-selected", b.dataset.t === t));
  document.querySelectorAll("main section").forEach((s) => s.classList.toggle("on", s.id === t));
  if (t === "lib" && $("kiwix").src === "about:blank") $("kiwix").src = "/kiwix/";
  if (t === "map") initMap();
  if (t === "sys") loadSys();
}
document.querySelectorAll("nav button").forEach((b) => (b.onclick = () => show(b.dataset.t)));

const MODES = [["dark", "Dark"], ["day", "Day"], ["night", "Night red"]];
let mode = store.get("mode", 0);
function applyMode() {
  document.documentElement.dataset.mode = MODES[mode][0];
  $("mode").textContent = MODES[mode][1];
  if (map) restyle();
}
$("mode").onclick = () => { mode = (mode + 1) % MODES.length; store.set("mode", mode); applyMode(); };

// Ask
const SEEDS = [
  "Fallout warning just came in. What do we do in the next hour in Boise?",
  "Build a basement fallout shelter with what is in a typical house",
  "Plan a vegan food system for four people on a quarter acre",
  "Treat a deep cut with no hospital",
  "Make nigori sake from scratch",
  "Pressure canning times for beans at Boise elevation",
  "Replace the serpentine belt on a 2022 Yukon XL Denali",
  "Bring up a LoRa mesh across a neighborhood",
];
SEEDS.forEach((s) => {
  const b = document.createElement("button");
  b.type = "button"; b.textContent = s;
  b.onclick = () => { $("q").value = s; submit(); };
  $("seeds").append(b);
});
const history = [];

function linkCites(el, sources) {
  const text = el.textContent;
  el.textContent = "";
  let last = 0;
  for (const m of text.matchAll(/\[(\d+)\]/g)) {
    const s = sources[+m[1] - 1];
    if (!s) continue;
    el.append(text.slice(last, m.index));
    const a = document.createElement("a");
    a.href = s.link; a.target = "_blank"; a.rel = "noopener"; a.title = s.title; a.textContent = m[0];
    el.append(a);
    last = m.index + m[0].length;
  }
  el.append(text.slice(last));
}

function renderSources(box, sources) {
  box.textContent = "";
  if (!sources.length) {
    box.textContent = "Nothing on this drive matched. Any answer below is unverified.";
    box.className = "err";
    return;
  }
  sources.forEach((s) => {
    const d = document.createElement("details");
    const sum = document.createElement("summary");
    sum.textContent = `[${s.n}] ${s.title} · ${s.source}`;
    const p = document.createElement("p");
    p.textContent = s.text;
    const a = document.createElement("a");
    a.href = s.link; a.target = "_blank"; a.rel = "noopener"; a.textContent = "Open source";
    d.append(sum, p, a);
    box.append(d);
  });
}

async function submit() {
  const q = $("q").value.trim();
  if (!q || $("go").disabled) return;
  $("empty")?.remove();
  $("q").value = "";
  $("go").disabled = true;
  const turn = document.createElement("div");
  turn.className = "turn";
  turn.innerHTML = '<p class="q"></p><div class="route">Searching the library.</div><div class="a"></div><div class="srcs"></div>';
  turn.querySelector(".q").textContent = q;
  $("turns").append(turn);
  turn.scrollIntoView({ block: "start" });
  const route = turn.querySelector(".route"), ans = turn.querySelector(".a"), box = turn.querySelector(".srcs");
  let sources = [], text = "", label = "";
  try {
    const r = await fetch("/api/ask", { method: "POST", body: JSON.stringify({ q, model: $("model").value, history: history.slice(-6) }) });
    const rd = r.body.pipeThrough(new TextDecoderStream()).getReader();
    let buf = "";
    for (;;) {
      const { value, done } = await rd.read();
      if (done) break;
      buf += value;
      let i;
      while ((i = buf.indexOf("\n\n")) >= 0) {
        const chunk = buf.slice(0, i); buf = buf.slice(i + 2);
        const ev = /^event: (.*)$/m.exec(chunk)?.[1];
        const data = JSON.parse(/^data: (.*)$/m.exec(chunk)?.[1] ?? "null");
        if (ev === "sources") { sources = data || []; renderSources(box, sources); route.textContent = "Loading model. The first answer takes longest."; }
        if (ev === "route") { label = data.reason; route.textContent = label; }
        if (ev === "token") { text += data; ans.textContent = text; }
        if (ev === "speed") route.textContent = `${label} · ${data.toFixed(1)} tok/s measured`;
        if (ev === "audit" && (data.figures?.length || data.cites?.length)) {
          const w = document.createElement("div"); w.className = "err";
          const parts = [];
          if (data.figures?.length) parts.push(`these figures are not in the sources: ${data.figures.join(", ")}`);
          if (data.cites?.length) parts.push(`these citations do not exist: ${data.cites.join(", ")}`);
          w.textContent = `Check before acting: ${parts.join("; ")}.`;
          ans.after(w);
        }
        if (ev === "error") { const e = document.createElement("div"); e.className = "err"; e.textContent = `The model could not answer: ${data}. The sources below are still valid.`; ans.after(e); route.textContent = ""; }
      }
    }
  } catch (e) {
    route.textContent = "Connection to Redline was lost.";
  }
  linkCites(ans, sources);
  history.push({ role: "user", content: q }, { role: "assistant", content: text });
  $("go").disabled = false;
}
$("f").onsubmit = (e) => { e.preventDefault(); submit(); };
$("q").onkeydown = (e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); submit(); } };

// Map
let map, here = store.get("here", null), pick = null, lm = [null, null], hasTerrain = false;
const markers = {};
const R = Math.PI / 180;

function flavor() {
  return mode === 1 ? "light" : "dark";
}
function style() {
  const s = {
    version: 8,
    glyphs: `${location.origin}/assets/fonts/{fontstack}/{range}.pbf`,
    sprite: `${location.origin}/assets/sprites/v4/${flavor()}`,
    sources: { streets: { type: "vector", tiles: [`${location.origin}/tiles/streets/{z}/{x}/{y}.mvt`], maxzoom: 15, attribution: "© OpenStreetMap, Protomaps" } },
    layers: basemaps.layers("streets", basemaps.namedFlavor(flavor()), { lang: "en" }),
  };
  if (hasTerrain) {
    s.sources.dem = { type: "raster-dem", tiles: [`${location.origin}/tiles/terrain/{z}/{x}/{y}.webp`], encoding: "terrarium", tileSize: 512, maxzoom: 12 };
    s.sources.contours = { type: "vector", tiles: [demSource.contourProtocolUrl({ multiplier: 3.28084, thresholds: { 8: [500, 2500], 10: [200, 1000], 12: [100, 500], 14: [40, 200] }, elevationKey: "ele", levelKey: "level", contourLayer: "contours" })], maxzoom: 15 };
    const first = s.layers.findIndex((l) => l.type === "symbol");
    const ink = mode === 1 ? "#7a5a36" : "#a98a64";
    s.layers.splice(first, 0,
      { id: "hill", type: "hillshade", source: "dem", paint: { "hillshade-exaggeration": 0.35 } },
      { id: "contour", type: "line", source: "contours", "source-layer": "contours", paint: { "line-color": ink, "line-width": ["match", ["get", "level"], 1, 1, 0.5], "line-opacity": 0.6 } },
      { id: "contour-label", type: "symbol", source: "contours", "source-layer": "contours", filter: [">", ["get", "level"], 0], layout: { "symbol-placement": "line", "text-field": ["concat", ["get", "ele"], " ft"], "text-font": ["Noto Sans Regular"], "text-size": 10 }, paint: { "text-color": ink } });
  }
  return s;
}

function restyle() {
  map.setStyle(style());
  const c = map.getContainer();
  c.style.filter = mode === 2 ? "grayscale(1) sepia(1) saturate(9) hue-rotate(-50deg) brightness(.6)" : "";
}

let demSource;
async function initMap() {
  if (map) { map.resize(); return; }
  const st = await (await fetch("/api/status")).json();
  if (!st.maps) {
    $("mapview").innerHTML = '<div class="none">The street map is not on this drive yet. Run the fetch step for map-streets to add it. Search and bearing tools still work.</div>';
    return;
  }
  hasTerrain = st.terrain;
  if (hasTerrain) {
    demSource = new mlcontour.DemSource({ url: `${location.origin}/tiles/terrain/{z}/{x}/{y}.webp`, encoding: "terrarium", maxzoom: 12, worker: true });
    demSource.setupMaplibre(maplibregl);
  }
  map = new maplibregl.Map({ container: "mapview", style: style(), center: here ? [here.lon, here.lat] : [-116.2, 43.61], zoom: 11, attributionControl: { compact: true } });
  map.addControl(new maplibregl.NavigationControl());
  map.addControl(new maplibregl.ScaleControl({ unit: "imperial" }));
  map.on("click", onMapClick);
  if (here) setHere(here.lat, here.lon, false);
  restyle();
}

function mark(key, lat, lon, color) {
  markers[key]?.remove();
  markers[key] = new maplibregl.Marker({ color }).setLngLat([lon, lat]).addTo(map);
}
function vector(a, b) {
  const p1 = a.lat * R, p2 = b.lat * R, dl = (b.lon - a.lon) * R;
  const h = Math.sin((p2 - p1) / 2) ** 2 + Math.cos(p1) * Math.cos(p2) * Math.sin(dl / 2) ** 2;
  const km = 12742 * Math.asin(Math.sqrt(h));
  const brg = (Math.atan2(Math.sin(dl) * Math.cos(p2), Math.cos(p1) * Math.sin(p2) - Math.sin(p1) * Math.cos(p2) * Math.cos(dl)) / R + 360) % 360;
  return { km, brg };
}
const decl = () => parseFloat($("decl").value) || 0;
const norm = (d) => ((d % 360) + 360) % 360;
const fmt = (d) => norm(d).toFixed(0).padStart(3, "0") + "°";

function setHere(lat, lon, fly = true) {
  here = { lat, lon };
  store.set("here", here);
  $("lat").value = lat.toFixed(5); $("lon").value = lon.toFixed(5);
  $("posout").textContent = `${lat.toFixed(5)}, ${lon.toFixed(5)}`;
  if (map) { mark("here", lat, lon, "#e5432d"); if (fly) map.flyTo({ center: [lon, lat], zoom: Math.max(map.getZoom(), 12) }); }
}
function target(lat, lon, name) {
  if (map) mark("tgt", lat, lon, "#2d7fe5");
  if (!here) { $("tgtout").textContent = "Set your position first."; return; }
  const v = vector(here, { lat, lon });
  $("tgtout").textContent = `${name ? name + "\n" : ""}${v.km.toFixed(2)} km / ${(v.km * 0.62137).toFixed(2)} mi\ntrue ${fmt(v.brg)}  magnetic ${fmt(v.brg - decl())}`;
}
function onMapClick(e) {
  const { lat, lng: lon } = e.lngLat;
  if (pick === "here") { setHere(lat, lon, false); pick = null; $("setpos").setAttribute("aria-pressed", false); return; }
  if (pick === "lm1" || pick === "lm2") {
    const i = pick === "lm1" ? 0 : 1;
    lm[i] = { lat, lon }; mark(pick, lat, lon, "#e0a526");
    $(pick).textContent = `Landmark ${i + 1} set`; $(pick).setAttribute("aria-pressed", false); pick = null;
    return;
  }
  target(lat, lon);
}
$("setpos").onclick = () => { pick = "here"; $("setpos").setAttribute("aria-pressed", true); show("map"); };
$("lm1").onclick = () => { pick = "lm1"; $("lm1").setAttribute("aria-pressed", true); };
$("lm2").onclick = () => { pick = "lm2"; $("lm2").setAttribute("aria-pressed", true); };
$("usell").onclick = () => {
  const la = parseFloat($("lat").value), lo = parseFloat($("lon").value);
  if (isFinite(la) && isFinite(lo)) setHere(la, lo);
};

// Resection on a local flat projection: accurate for landmarks you can actually see.
$("fix").onclick = () => {
  const b1 = parseFloat($("b1").value), b2 = parseFloat($("b2").value);
  if (!lm[0] || !lm[1] || !isFinite(b1) || !isFinite(b2)) { $("fixout").textContent = "Set both landmarks and both bearings."; return; }
  const k = Math.cos(lm[0].lat * R);
  const t1 = (b1 + decl()) * R, t2 = (b2 + decl()) * R;
  const d1 = [Math.sin(t1), Math.cos(t1)], d2 = [Math.sin(t2), Math.cos(t2)];
  const dx = (lm[1].lon - lm[0].lon) * k, dy = lm[1].lat - lm[0].lat;
  const det = d1[0] * d2[1] - d1[1] * d2[0];
  if (Math.abs(det) < 0.17) { $("fixout").textContent = "Bearings are too close together. Pick landmarks at least 30° apart, ideally near 90°."; return; }
  const t = (dx * d2[1] - dy * d2[0]) / det;
  const lat = lm[0].lat + t * d1[1], lon = lm[0].lon + (t * d1[0]) / k;
  setHere(lat, lon);
  $("fixout").textContent = `Fix: ${lat.toFixed(5)}, ${lon.toFixed(5)}\nCheck it against the terrain around you.`;
};

// Low-precision solar position (NOAA formulation), good to about a degree.
function sunPos(date, lat, lon) {
  const d = date.getTime() / 86400000 + 2440587.5 - 2451545.0;
  const L = norm(280.46 + 0.9856474 * d), g = norm(357.528 + 0.9856003 * d) * R;
  const lam = (L + 1.915 * Math.sin(g) + 0.02 * Math.sin(2 * g)) * R, eps = (23.439 - 4e-7 * d) * R;
  const ra = Math.atan2(Math.cos(eps) * Math.sin(lam), Math.cos(lam)), dec = Math.asin(Math.sin(eps) * Math.sin(lam));
  const ha = (norm(280.46061837 + 360.98564736629 * d + lon) * R) - ra, p = lat * R;
  const alt = Math.asin(Math.sin(p) * Math.sin(dec) + Math.cos(p) * Math.cos(dec) * Math.cos(ha));
  const az = Math.atan2(-Math.cos(dec) * Math.sin(ha), Math.sin(dec) * Math.cos(p) - Math.cos(dec) * Math.sin(p) * Math.cos(ha));
  return { alt: alt / R, az: norm(az / R) };
}
const nowLocal = new Date(Date.now() - new Date().getTimezoneOffset() * 60000).toISOString().slice(0, 16);
$("when").value = nowLocal;
$("sun").onclick = () => {
  const p = here || { lat: 43.61, lon: -116.2 };
  const s = sunPos(new Date($("when").value), p.lat, p.lon);
  const shadow = norm(s.az + 180);
  $("sunout").textContent = s.alt < 0 ? `Sun is below the horizon (${s.alt.toFixed(0)}°).` : `Sun: true ${fmt(s.az)}, altitude ${s.alt.toFixed(0)}°\nShadows point true ${fmt(shadow)}\nMagnetic ${fmt(s.az - decl())}`;
};

// Search and nearby
function hit(p, box) {
  const b = document.createElement("button");
  b.className = "hit";
  const name = document.createElement("b"); name.textContent = p.name || p.addr || p.cat;
  const sub = document.createElement("span");
  sub.textContent = [p.addr, p.city].filter(Boolean).join(", ") + (p.km ? `  ${p.km.toFixed(1)} km  true ${fmt(p.bearing)}` : "");
  b.append(name, sub);
  b.onclick = () => { map?.flyTo({ center: [p.lon, p.lat], zoom: 15 }); target(p.lat, p.lon, p.name || p.addr); };
  box.append(b);
}
async function find() {
  const q = $("ps").value.trim();
  if (!q) return;
  const r = (await (await fetch("/api/places?q=" + encodeURIComponent(q))).json()) || [];
  $("hits").textContent = "";
  if (!r.length) $("hits").textContent = "No match on this drive.";
  r.forEach((p) => hit(p, $("hits")));
}
$("psgo").onclick = find;
$("ps").onkeydown = (e) => { if (e.key === "Enter") find(); };
[["parts", "Auto parts"], ["medical", "Medical"], ["water", "Water"], ["fuel", "Fuel"], ["food", "Food"], ["supply", "Supplies"], ["shelter", "Shelter"], ["comms", "Comms"], ["infrastructure", "Dams & power"], ["risk", "Risk sites"], ["mine", "Mines"]].forEach(([c, l]) => {
  const b = document.createElement("button");
  b.className = "small"; b.textContent = l;
  b.onclick = async () => {
    if (!here) { $("near").textContent = "Set your position first."; return; }
    const r = (await (await fetch(`/api/nearby?lat=${here.lat}&lon=${here.lon}&cat=${c}`)).json()) || [];
    $("near").textContent = "";
    if (!r?.length) $("near").textContent = "None found near here.";
    (r || []).forEach((p) => hit(p, $("near")));
  };
  $("cats").append(b);
});
function layerToggle(id, ids, prop) {
  $(id).onclick = () => {
    const on = $(id).getAttribute("aria-pressed") !== "true";
    $(id).setAttribute("aria-pressed", on);
    ids.forEach((l) => map?.getLayer(l) && map.setLayoutProperty(l, "visibility", on ? "visible" : "none"));
  };
}
layerToggle("tcontour", ["contour", "contour-label"]);
layerToggle("thill", ["hill"]);

// System
async function loadSys() {
  const s = await (await fetch("/api/status")).json();
  const h = s.hardware;
  const gpus = (h.gpus || []).map((g) => `${g.name}, ${g.vram_gb.toFixed(0)} GB`).join("; ") || "none in use";
  const box = $("sysout");
  box.innerHTML = `<h2>This machine</h2><p></p><h2>Models</h2><div class="tblwrap"><table><thead><tr><th>Model</th><th>Size</th><th>Runs on</th><th>Est tok/s</th><th>State</th></tr></thead><tbody></tbody></table></div><h2>Services</h2><p class="svc"></p>`;
  box.querySelector("p").textContent = `${h.os}/${h.arch}, ${h.cores} cores, ${h.ram_gb.toFixed(0)} GB RAM, ${h.mem_bw_gbs.toFixed(0)} GB/s memory. GPU: ${gpus}. Backend: ${h.backend}.`;
  const tb = box.querySelector("tbody");
  s.models.forEach((m) => {
    const tr = document.createElement("tr");
    const state = m.Loaded ? "loaded" : m.Installed ? "on drive" : "not on drive";
    [m.Title, m.SizeGB.toFixed(1) + " GB", m.Fits ? m.Where : "does not fit", m.Fits ? m.EstTPS.toFixed(1) : "", state].forEach((t, i) => {
      const td = document.createElement("td");
      if (i === 1 || i === 3) td.className = "n";
      if (i === 4) { const sp = document.createElement("span"); sp.className = "tag" + (m.Loaded ? " live" : ""); sp.textContent = t; td.append(sp); } else td.textContent = t;
      tr.append(td);
    });
    tb.append(tr);
  });
  box.querySelector(".svc").textContent = `Library ${s.library ? "online" : "not on this drive"}. Street map ${s.maps ? "online" : "missing"}. Terrain ${s.terrain ? "online" : "missing"}. Places ${s.places ? "online" : "missing"}.`;
}
applyMode();

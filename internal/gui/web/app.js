"use strict";
const $ = (id) => document.getElementById(id);
const token = location.hash.slice(1);
let state = { connected: false };
let view = "machine";

async function api(path, body, raw) {
  const opt = { headers: { "X-Token": token } };
  if (body !== undefined) {
    opt.method = "POST";
    opt.body = body instanceof Blob ? body : JSON.stringify(body);
  }
  let r;
  try {
    r = await fetch("/api/" + path, opt);
  } catch {
    throw new Error("amirc is no longer running on this computer.");
  }
  if (!r.ok) {
    const text = await r.text();
    let message = text;
    try { message = JSON.parse(text).error; } catch { /* plain text */ }
    throw new Error(message);
  }
  return raw ? r : r.json();
}

function fail(e) {
  $("error").textContent = e ? e.message[0].toUpperCase() + e.message.slice(1) : "";
  $("error").hidden = !e;
}

// Runs an action from a click or key press and shows its failure.
async function act(f, button) {
  fail(null);
  if (button) button.disabled = true;
  try {
    await f();
  } catch (e) {
    fail(e);
    await refreshState();
  } finally {
    if (button) button.disabled = false;
  }
}

function el(tag, props = {}, ...children) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...children);
  return e;
}
const row = (...cells) => el("tr", {}, ...cells);
const cell = (text, className = "") => el("td", { className }, text);
const hex = (n) => "$" + n.toString(16).toUpperCase().padStart(8, "0");

/* ---- connection ---- */

async function refreshState() {
  const was = state.connected;
  try { state = await api("state"); } catch (e) { state = { connected: false }; fail(e); }
  $("status").textContent = state.connected ? `${state.port}: ${state.detail}` : state.lost || "Not connected";
  $("disconnect").hidden = !state.connected;
  $("outdated").hidden = !state.outdated;
  if (state.outdated && !$("update").disabled) {
    $("outdated-text").textContent = `amircd on the Amiga is version ${state.outdated}; this program carries ${state.newest}.`;
  }
  if (was !== state.connected) show(view);
}

function show(name) {
  view = name;
  if (name !== "screen" || !state.connected) stopLive();
  const agent = state.active === "agent";
  const blocked = state.connected && !agent && (name === "files" || name === "shell" || name === "floppy");
  for (const s of document.querySelectorAll("main > section")) {
    s.hidden = s.id !== (state.connected ? name : "connect") || blocked;
  }
  $("needs-agent").hidden = !blocked;
  for (const e of document.querySelectorAll(".agent-only")) e.hidden = !agent;
  for (const b of document.querySelectorAll("nav button")) {
    b.disabled = !state.connected;
    if (state.connected && b.dataset.view === name) b.setAttribute("aria-current", "page");
    else b.removeAttribute("aria-current");
  }
  if (!state.connected) loadPorts();
  else if (!blocked && loaders[name]) act(loaders[name]);
}

async function loadPorts() {
  const { ports } = await api("ports").catch(() => ({ ports: null }));
  const list = ports || [];
  $("ports").replaceChildren(...list.map((p) => el("option", { value: p.Name }, p.Description)));
  $("port-hint").textContent = list.length
    ? "Found: " + list.map((p) => p.Description ? `${p.Name} (${p.Description})` : p.Name).join(", ")
    : "No serial ports found. sim:agent, sim:sad and sim:wack are simulators to try this without an Amiga.";
  if (!$("port").value) $("port").value = state.port || (list.length === 1 ? list[0].Name : "");
}

$("connect-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  $("go").textContent = "Connecting…";
  act(async () => {
    await api("connect", {
      Port: $("port").value.trim(), Method: $("method").value,
      Baud: Number($("baud").value), Fast: Number($("fast").value), Crash: $("crash").checked,
    });
    browsing = "";
    cwd = "SYS:";
    $("prompt").textContent = cwd + ">";
    await refreshState();
  }, $("go")).finally(() => { $("go").textContent = "Connect"; });
});
$("disconnect").addEventListener("click", () => act(async () => { await api("disconnect", {}); await refreshState(); }));
for (const b of document.querySelectorAll("nav button")) b.addEventListener("click", () => { fail(null); show(b.dataset.view); });

async function machineOp(op, path = "") {
  await api("machine", { Op: op, Path: path });
  await refreshState();
}

/* ---- machine ---- */

async function loadMachine() {
  showAgent();
  const s = await api("system");
  const facts = [
    ["Kickstart", `${s.release} (exec ${s.version}.${s.revision})`], ["Processor", s.cpu],
    ["Video", `${s.vblankHz} Hz`], ["ExecBase", hex(s.execBase)],
  ];
  $("facts").replaceChildren(...facts.flatMap(([k, v]) => [el("dt", {}, k), el("dd", {}, v)]));
  $("regions").replaceChildren(...(s.memory || []).map((m) => {
    const size = m.upper - m.lower;
    const used = el("td", {}, el("meter", { min: 0, max: size, value: Math.max(size - m.free, 0), title: `${Math.round((1 - m.free / size) * 100)}% in use` }));
    return row(cell(hex(m.lower), "code"), cell(hex(m.upper), "code"), cell(m.chip ? "chip" : "fast"),
      cell(`${Math.round(m.free / 1024)} KB`, "num"), used, cell(m.name));
  }));
}
// The browser saves it and shows the progress.
$("rom").addEventListener("click", () => el("a", { href: "/api/rom?token=" + encodeURIComponent(token), download: "" }).click());
$("reboot").addEventListener("click", () => {
  if (confirm("Reboot the Amiga? Unsaved work there is lost.")) act(() => machineOp("reboot"), $("reboot"));
});

/* ---- amircd itself ---- */

function showAgent() {
  const agent = state.active === "agent", path = state.path || "";
  $("agent-state").textContent = !agent
    ? "It is not in use: this connection goes through the ROM debugger." + (state.active === "wack" ? "" : " This debugger cannot install it.")
    : `Version ${state.version} is running` + (path ? ` from ${path}.` : ".")
      + (/^(ram|ram disk):/i.test(path) ? " That is the RAM disk, so it is gone after a reboot." : "")
      + (state.outdated ? ` This program carries ${state.newest}.` : " It is up to date.");
  $("install-form").hidden = state.active !== "agent" && state.active !== "wack";
  if (!$("install-path").value) $("install-path").value = state.place;
  $("update-too").disabled = !state.outdated;
}

// Shows that the Amiga is being written to while f runs.
const replaceAgent = (what, button, f) => act(async () => {
  $("agent-state").textContent = $("outdated-text").textContent = `${what} amircd; please leave the Amiga on.`;
  try { await f(); } finally { showAgent(); }
  $("method").value = "auto"; // it is amircd now
  show(view);
}, button);

for (const b of [$("update"), $("update-too")]) {
  b.addEventListener("click", () => {
    if (!confirm(`Replace amircd ${state.outdated} on the Amiga with ${state.newest}? It takes about half a minute.`)) return;
    replaceAgent("Updating", b, () => machineOp("update"));
  });
}
$("install-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const path = $("install-path").value.trim();
  if (!confirm(`Write amircd ${state.newest} to ${path} on the Amiga and start it? A file of that name is replaced. It takes up to a minute.`)) return;
  replaceAgent("Installing", $("install"), () => machineOp("install", path));
});
$("quit").addEventListener("click", () => {
  if (confirm("End amircd on the Amiga? You have to start it there to connect again.")) act(() => machineOp("quit"), $("quit"));
});
for (const b of document.querySelectorAll(".save-agent")) {
  b.addEventListener("click", () => act(async () => {
    const r = await api("agent?name=" + b.dataset.name, undefined, true);
    const url = URL.createObjectURL(await r.blob());
    el("a", { href: url, download: b.dataset.name }).click();
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  }, b));
}

/* ---- screen ---- */

const canvas = $("canvas"), picture = $("picture"), paint = canvas.getContext("2d");
let screenScale = [1, 1], live = null;

function sizeCanvas(width, height, scaleX, scaleY) {
  if (canvas.width === width && canvas.height === height && screenScale[0] === scaleX && screenScale[1] === scaleY) return;
  canvas.width = width;
  canvas.height = height;
  screenScale = [scaleX, scaleY];
  // Screens of 320 pixels are shown twice as large.
  canvas.style.width = width * scaleX * (width * scaleX < 400 ? 2 : 1) + "px";
  canvas.style.aspectRatio = `${width * scaleX} / ${height * scaleY}`;
  picture.style.setProperty("--shape", (width * scaleX) / (height * scaleY));
}

function drawUpdate(u, pixels) {
  $("shot-info").textContent = u.problem ? u.problem[0].toUpperCase() + u.problem.slice(1) : u.width ? `Live: ${u.width} x ${u.height}, ${u.colours} colours` : "Reading the screen…";
  if (!u.width) return;
  sizeCanvas(u.width, u.height, u.scaleX, u.scaleY);
  let at = 0;
  for (const [y, n] of u.rows) {
    const size = n * u.width * 4;
    paint.putImageData(new ImageData(new Uint8ClampedArray(pixels.buffer, pixels.byteOffset + at, size), u.width, n), 0, y);
    at += size;
  }
  $("pointer").hidden = u.x < 0 || u.y < 0 || u.x >= u.width || u.y >= u.height;
  $("pointer").style.left = (u.x / u.width) * 100 + "%";
  $("pointer").style.top = (u.y / u.height) * 100 + "%";
}

// Splits the stream into updates: twice a length and that many bytes.
async function readLive(stream) {
  const reader = stream.getReader();
  let have = new Uint8Array(0);
  async function take(n) {
    const parts = [have];
    let size = have.length;
    while (size < n) {
      const { done, value } = await reader.read();
      if (done) return null;
      parts.push(value);
      size += value.length;
    }
    const all = new Uint8Array(size);
    let at = 0;
    for (const p of parts) { all.set(p, at); at += p.length; }
    have = all.slice(n);
    return all.slice(0, n);
  }
  async function block() {
    const size = await take(4);
    return size && take(new DataView(size.buffer).getUint32(0));
  }
  for (;;) {
    const head = await block();
    const pixels = head && await block();
    if (!pixels) return;
    drawUpdate(JSON.parse(new TextDecoder().decode(head)), pixels);
  }
}

function stopLive() {
  if (live) live.abort();
  live = null;
}

// Shows the screen until another page or window is in front.
async function startLive() {
  if (live || document.hidden) return;
  const mine = live = new AbortController();
  try {
    const r = await fetch("/api/live", { headers: { "X-Token": token }, signal: mine.signal });
    if (r.headers.has("X-Too-Old")) {
      $("shot").hidden = false;
      return await takeShot();
    }
    if (!r.ok) throw new Error(JSON.parse(await r.text()).error);
    $("shot").hidden = true;
    await readLive(r.body);
    await refreshState(); // the connection has ended
  } catch (e) {
    if (mine.signal.aborted) return;
    $("shot-info").textContent = "";
    throw e;
  } finally {
    if (live === mine) live = null;
  }
}

async function takeShot() {
  $("shot-info").textContent = "Reading the screen…";
  try {
    const r = await api("screen", undefined, true);
    const image = await createImageBitmap(await r.blob());
    const [sx, sy] = r.headers.get("X-Pixel-Scale").split(" ").map(Number);
    sizeCanvas(image.width / sx, image.height / sy, sx, sy);
    paint.imageSmoothingEnabled = false;
    paint.drawImage(image, 0, 0, canvas.width, canvas.height);
    $("shot-info").textContent = decodeURIComponent(r.headers.get("X-Screen"));
  } catch (e) {
    $("shot-info").textContent = "";
    throw e;
  }
}

// An older amircd and the ROM debugger only offer single pictures.
const loadScreen = () => {
  $("shot").hidden = state.active === "agent";
  return state.active === "agent" ? startLive() : takeShot();
};
document.addEventListener("visibilitychange", () => {
  if (document.hidden) stopLive();
  else if (view === "screen" && state.active === "agent") act(startLive);
});
$("shot").addEventListener("click", () => act(takeShot, $("shot")));
$("full").addEventListener("click", () => act(async () => {
  await picture.requestFullscreen();
  picture.focus();
  // Chrome and Edge then also pass on the Command, Windows and Escape keys.
  await navigator.keyboard?.lock?.().catch(() => {});
}));
$("save-shot").addEventListener("click", () => act(async () => {
  if (!canvas.width) return;
  const big = el("canvas", { width: canvas.width * screenScale[0], height: canvas.height * screenScale[1] });
  const c = big.getContext("2d");
  c.imageSmoothingEnabled = false;
  c.drawImage(canvas, 0, 0, big.width, big.height);
  const url = URL.createObjectURL(await new Promise((r) => big.toBlob(r)));
  el("a", { href: url, download: "amiga.png" }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}));

// Input goes out in order, one request at a time. Moves that wait merge.
let inputs = [], sending = false;
function sendInput(ev) {
  if (state.active !== "agent") return;
  const last = inputs[inputs.length - 1];
  if (ev.Kind === "move" && last?.Kind === "move") inputs.pop();
  inputs.push(ev);
  if (sending) return;
  sending = true;
  (async () => {
    try {
      while (inputs.length) await api("input", { Events: inputs.splice(0) });
    } catch (e) {
      inputs = [];
      fail(e);
      await refreshState();
    } finally {
      sending = false;
    }
  })();
}

function sendMove(ev) {
  const box = canvas.getBoundingClientRect();
  const place = (v, from, size, count) => Math.min(Math.max(Math.floor((v - from) / size * count), 0), count - 1);
  sendInput({ Kind: "move", X: place(ev.clientX, box.left, box.width, canvas.width), Y: place(ev.clientY, box.top, box.height, canvas.height) });
}
const buttonNames = ["left", "middle", "right"];
canvas.addEventListener("pointermove", sendMove);
// Pressing a second button while one is held only sends mouse events, not pointer events.
canvas.addEventListener("pointerdown", (ev) => canvas.setPointerCapture(ev.pointerId));
canvas.addEventListener("mousedown", (ev) => {
  ev.preventDefault();
  picture.focus();
  if (!buttonNames[ev.button]) return;
  sendMove(ev);
  sendInput({ Kind: "button", Name: buttonNames[ev.button], Down: true });
});
canvas.addEventListener("mouseup", (ev) => {
  if (!buttonNames[ev.button]) return;
  sendMove(ev);
  sendInput({ Kind: "button", Name: buttonNames[ev.button], Down: false });
});
canvas.addEventListener("contextmenu", (ev) => ev.preventDefault());

let heldKeys = new Set();
function sendKey(ev, down) {
  sendInput({ Kind: "key", Name: ev.code, Down: down, Caps: ev.getModifierState("CapsLock") });
  if (down) heldKeys.add(ev.code);
  else heldKeys.delete(ev.code);
}
picture.addEventListener("keydown", (ev) => {
  if (state.active !== "agent" || ev.isComposing) return;
  if (ev.code === "Escape" && ev.ctrlKey) { picture.blur(); return; }
  ev.preventDefault();
  // Drop repeats that would only pile up behind a slow line.
  if (ev.repeat && sending) return;
  sendKey(ev, true);
});
picture.addEventListener("keyup", (ev) => {
  if (state.active !== "agent") return;
  ev.preventDefault();
  sendKey(ev, false);
  // macOS does not report the release of keys pressed together with Command.
  if (ev.key === "Meta") for (const code of heldKeys) if (!/^(Shift|Control|Alt|Meta)/.test(code)) {
    sendInput({ Kind: "key", Name: code, Down: false });
    heldKeys.delete(code);
  }
});
const amigaKeys = { lamiga: "MetaLeft", ramiga: "MetaRight" };
picture.addEventListener("blur", () => {
  heldKeys.clear();
  for (const id in amigaKeys) $(id).setAttribute("aria-pressed", "false");
  sendInput({ Kind: "release" });
});
for (const id in amigaKeys) {
  // Keep the focus on the picture, which would let go of all keys otherwise.
  $(id).addEventListener("mousedown", (ev) => ev.preventDefault());
  $(id).addEventListener("click", () => {
    picture.focus();
    const down = $(id).getAttribute("aria-pressed") !== "true";
    $(id).setAttribute("aria-pressed", down);
    sendInput({ Kind: "key", Name: amigaKeys[id], Down: down });
  });
}

/* ---- files ---- */

let browsing = "";

async function openDir(dir, open = "") {
  const r = await api(`files?dir=${encodeURIComponent(dir)}&open=${encodeURIComponent(open)}`);
  browsing = r.dir;
  $("dir").value = r.dir;
  r.entries.sort((a, b) => b.dir - a.dir || a.name.localeCompare(b.name));
  $("entries").replaceChildren(...r.entries.map(entryRow));
  if (!r.entries.length) $("entries").append(row(el("td", { colSpan: 5, className: "hint" }, "This directory is empty. Drop files here to send them.")));
}

function protection(bits) {
  return [..."hsparwed"].map((c, i) => (((bits >> (7 - i)) & 1) === 1) !== (i >= 4) ? c : "-").join("");
}

function entryRow(e) {
  const open = el("button", { className: e.dir ? "open dir" : "open", title: e.comment }, e.name);
  open.addEventListener("click", () => act(() => e.dir ? openDir(browsing, e.name) : download(e.name), open));
  const op = (label, f) => {
    const b = el("button", { ariaLabel: `${label} ${e.name}` }, label);
    b.addEventListener("click", () => act(f, b));
    return b;
  };
  return row(
    el("td", {}, open), cell(e.dir ? "directory" : e.size.toLocaleString(), "num"), cell(protection(e.prot), "code"),
    cell(new Date(e.modified).toLocaleString([], { dateStyle: "medium", timeStyle: "short" })),
    el("td", {},
      op("Rename", async () => {
        const to = prompt(`New name for ${e.name}`, e.name);
        if (to && to !== e.name) { await api("file", { Op: "rename", Dir: browsing, Name: e.name, To: to }); await openDir(browsing); }
      }), " ",
      op("Delete", async () => {
        if (confirm(`Delete ${browsing}${/[:/]$/.test(browsing) ? "" : "/"}${e.name}?`)) { await api("file", { Op: "delete", Dir: browsing, Name: e.name }); await openDir(browsing); }
      })));
}

async function download(name) {
  const path = browsing + (/[:/]$/.test(browsing) ? "" : "/") + name;
  const r = await api("download?path=" + encodeURIComponent(path), undefined, true);
  const url = URL.createObjectURL(await r.blob());
  el("a", { href: url, download: name }).click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

async function send(files) {
  const dir = browsing;
  try {
    for (const f of files) {
      $("send").textContent = `Sending ${f.name}…`;
      await api(`upload?dir=${encodeURIComponent(dir)}&name=${encodeURIComponent(f.name)}`, f);
    }
  } finally {
    $("send").textContent = "Send files…";
  }
  await openDir(dir);
}

async function loadFiles() {
  const { volumes } = await api("files");
  const kinds = { volume: 0, assign: 1 };
  const list = (volumes || []).filter((v) => v.kind in kinds).sort((a, b) => kinds[a.kind] - kinds[b.kind] || a.name.localeCompare(b.name));
  $("volumes").replaceChildren(...list.map((v) => {
    const b = el("button", {}, v.name, " ", el("small", {}, v.kind));
    b.addEventListener("click", () => act(() => openDir(v.name)));
    return el("li", {}, b);
  }));
  showMount(await api("mount"));
  await openDir(browsing || "SYS:");
}

function showMount(m) {
  $("mount-off").hidden = !!m.dir;
  $("mount-on").hidden = !m.dir;
  $("mount-text").textContent = m.dir ? `${m.dir} is the disk ${m.volume}: on the Amiga${m.readOnly ? ", read only" : ""}.` : "";
}
$("mount-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  act(async () => {
    await api("mount", { Dir: $("mount-dir").value.trim(), Name: $("mount-name").value.trim(), ReadOnly: $("mount-ro").checked });
    await loadFiles();
  }, $("mount"));
});
$("unmount").addEventListener("click", () => act(async () => { await api("mount", {}); await loadFiles(); }, $("unmount")));
$("up").addEventListener("click", () => act(() => openDir(browsing, "/")));
$("dir").addEventListener("keydown", (ev) => { if (ev.key === "Enter") act(() => openDir($("dir").value)); });
$("new-dir").addEventListener("click", () => act(async () => {
  const name = prompt("Name of the new directory");
  if (name) { await api("file", { Op: "mkdir", Dir: browsing, Name: name }); await openDir(browsing); }
}));
$("send").addEventListener("click", () => $("picker").click());
$("picker").addEventListener("change", () => { const f = [...$("picker").files]; $("picker").value = ""; act(() => send(f), $("send")); });
$("drop").addEventListener("dragover", (ev) => { ev.preventDefault(); $("drop").classList.add("over"); });
$("drop").addEventListener("dragleave", () => $("drop").classList.remove("over"));
$("drop").addEventListener("drop", (ev) => { ev.preventDefault(); $("drop").classList.remove("over"); act(() => send([...ev.dataTransfer.files]), $("send")); });

/* ---- floppy ---- */

let adfUrl = "", watching = null;

const floppyButtons = ["drive", "floppy-look", "floppy-read", "floppy-write"];

// Follows a copy, which goes on inside amirc, until it ends.
function watchCopy(announce) {
  watching ||= (async () => {
    for (const id of floppyButtons) $(id).disabled = true;
    try {
      for (;;) {
        const c = await api("floppy/progress");
        $("floppy-running").hidden = !!c.ended;
        if (c.ended) {
          if (announce || (c.total && !c.writing && !c.error)) await copyEnded(c);
          return;
        }
        announce = true;
        $("drive").value = `DF${c.drive}:`;
        $("floppy-text").textContent = c.writing ? `Writing DF${c.drive}:…` : `Reading DF${c.drive}:…`;
        $("floppy-bar").max = c.total;
        $("floppy-bar").value = c.done;
        $("floppy-count").textContent = `${c.done / 1024} of ${c.total / 1024} KB`;
        await new Promise((r) => setTimeout(r, 700));
      }
    } finally {
      for (const id of floppyButtons) $(id).disabled = false;
      $("floppy-running").hidden = true;
      watching = null;
    }
  })();
  return watching;
}

async function copyEnded(c) {
  $("floppy-text").textContent = "";
  if (c.error) throw new Error(c.error);
  if (c.writing) {
    $("floppy-text").textContent = `DF${c.drive}: is written, read back and compared.`;
    return;
  }
  const r = await api("floppy/image", undefined, true);
  if (adfUrl) URL.revokeObjectURL(adfUrl);
  adfUrl = URL.createObjectURL(await r.blob());
  $("save-adf").href = adfUrl;
  $("save-adf").download = `df${c.drive}.adf`;
  $("save-adf").hidden = false;
  $("floppy-text").textContent = `DF${c.drive}: is read.` + (c.warning ? ` Attention: ${c.warning}.` : "");
}

async function lookAtFloppy() {
  $("floppy-text").textContent = "Looking at the floppy…";
  try {
    const { text } = await api("floppy?drive=" + $("drive").value);
    $("floppy-text").textContent = `${$("drive").value} holds ${text}.`;
    return text;
  } catch (e) {
    $("floppy-text").textContent = "";
    throw e;
  }
}
$("floppy-look").addEventListener("click", () => act(lookAtFloppy, $("floppy-look")));
$("floppy-read").addEventListener("click", () => act(async () => {
  $("save-adf").hidden = true;
  await api(`floppy?op=read&drive=${$("drive").value}`, {});
  await watchCopy(true);
}));
$("floppy-write").addEventListener("click", () => $("adf-picker").click());
$("adf-picker").addEventListener("change", () => {
  const [file] = $("adf-picker").files;
  $("adf-picker").value = "";
  if (file) act(async () => {
    if (file.size % 901120 || !file.size) throw new Error(`${file.name} is not an ADF. An ADF has 901,120 bytes, or twice that for a high density disk.`);
    const text = await lookAtFloppy();
    if (!confirm(`${$("drive").value} holds ${text}. Erase it and write ${file.name}?`)) return;
    $("save-adf").hidden = true;
    await api(`floppy?op=write&drive=${$("drive").value}`, file);
    await watchCopy(true);
  }, $("floppy-write"));
});
$("floppy-stop").addEventListener("click", () => act(() => api("interrupt", {}), $("floppy-stop")));

/* ---- shell ---- */

let cwd = "SYS:", history = [], histPos = 0;

function print(text) {
  $("output").append(text);
  $("output").scrollTop = $("output").scrollHeight;
}
$("shell-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const line = $("line").value.trim();
  if (!line || $("line").readOnly) return;
  history.push(line);
  histPos = history.length;
  $("line").value = "";
  $("line").readOnly = true;
  $("stop").hidden = false;
  print(`${cwd}> ${line}\n`);
  act(async () => {
    const r = await api("run", { Dir: cwd, Command: line });
    cwd = r.dir;
    $("prompt").textContent = cwd + ">";
    if (r.output) print(r.output.endsWith("\n") ? r.output : r.output + "\n");
    if (r.interrupted) print("(interrupted)\n");
    else if (r.rc) print(`(return code ${r.rc})\n`);
  }).finally(() => { $("line").readOnly = false; $("stop").hidden = true; $("line").focus(); });
});
$("line").addEventListener("keydown", (ev) => {
  const step = { ArrowUp: -1, ArrowDown: 1 }[ev.key];
  if (!step || histPos + step < 0 || histPos + step > history.length) return;
  ev.preventDefault();
  histPos += step;
  $("line").value = history[histPos] || "";
});
$("stop").addEventListener("click", () => act(() => api("interrupt", {})));

/* ---- system ---- */

let kind = "tasks";
async function loadSystem() {
  for (const b of $("kinds").children) b.setAttribute("aria-pressed", b.dataset.kind === kind);
  const versions = kind === "libs" || kind === "devs";
  $("extra-head").textContent = versions ? "Version" : kind === "tasks" ? "State" : "";
  const nodes = await api("list?kind=" + kind) || [];
  $("nodes").replaceChildren(...nodes.map((n) => row(cell(hex(n.addr), "code"), cell(String(n.pri), "num"),
    cell(versions ? `${n.version || 0}.${n.revision || 0}, ${n.openCount || 0} users` : n.state || ""), cell(n.name))));
}
for (const b of $("kinds").children) b.addEventListener("click", () => { kind = b.dataset.kind; act(loadSystem); });

/* ---- memory ---- */

const page = 512;
let memAddr = 0;
async function showMem(addr) {
  const r = await api(`mem?addr=${addr}&len=${page}`);
  memAddr = r.addr;
  $("addr").value = hex(memAddr).slice(1);
  $("dump").textContent = r.text;
}
const step = (n) => act(() => showMem(((memAddr + n) >>> 0).toString(16)));
$("mem-form").addEventListener("submit", (ev) => { ev.preventDefault(); act(() => showMem($("addr").value)); });
$("mem-back").addEventListener("click", () => step(-page));
$("mem-next").addEventListener("click", () => step(page));
$("poke-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  act(async () => { await api("mem", { Addr: $("poke-addr").value, Hex: $("poke-hex").value }); await showMem(memAddr.toString(16)); });
});

/* ---- debugger ---- */

async function loadDebugger() {
  const stopped = state.active !== "agent";
  $("dbg-on").hidden = !stopped;
  $("dbg-off").hidden = stopped;
  $("installer").hidden = state.active !== "wack";
  if (stopped) $("regs").textContent = (await api("regs")).text;
}
$("enter").addEventListener("click", () => act(() => machineOp("debug"), $("enter")));
$("resume").addEventListener("click", () => act(() => machineOp("resume"), $("resume")));

const loaders = {
  machine: loadMachine, screen: loadScreen, files: loadFiles, system: loadSystem,
  memory: () => showMem(memAddr.toString(16)), debugger: loadDebugger,
  shell: async () => $("line").focus(), floppy: () => watchCopy(false),
};

(async () => {
  await refreshState();
  if (state.port) $("port").value = state.port;
  if (state.method) $("method").value = state.method;
  if (state.baud) { $("baud").value = state.baud; $("fast").value = state.fast; }
  show(view);
  setInterval(refreshState, 4000);
})();

// The panel's handlers, driven with fake Herdr modules (tests/fake-herdr): the data rules run in
// board_test.go's node snippets, and this holds what those cannot: that Accept asks first, runs
// one accept at a time, says why it was refused, closes on success, and that its click does not
// open the row's space. Run: node --import tests/fake-herdr/hooks.mjs tests/board-main.mjs [mod folder]

import { state, calls, theme } from "herdr";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const folder = process.argv[2] ?? "mods/shp-board";
const { default: Board } = await import(pathToFileURL(join(folder, "main.js")).href);

let failed = 0;
const ok = (yes, why) => {
  if (yes) return;
  console.error("FAIL:", why);
  failed++;
};
const eq = (got, want, what) =>
  ok(JSON.stringify(got) === JSON.stringify(want), `${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);

const reset = () => {
  state.props = {};
  state.spaces = [];
  state.machines = '{"machines":[]}';
  state.exec = async () => ({ code: 0, stdout: "[]", stderr: "" });
  for (const list of Object.values(calls)) list.length = 0;
};

const fakeCx = () => {
  const cx = {
    pending: [],
    notified: 0,
    notify() { cx.notified++; },
    spawn(fn) { cx.pending.push(Promise.resolve().then(() => fn(cx))); },
    timers: [],
    timer: { every: (ms, fn) => cx.timers.push({ ms, fn }) },
    focus_handle: () => ({ focus() {} }),
    stop_propagation() {},
  };
  return cx;
};
// Wait for every spawned task, and the tasks those spawn.
const settle = async (cx) => {
  while (cx.pending.length) await Promise.all(cx.pending.splice(0));
};
const tick = () => new Promise((done) => setTimeout(done, 0));

// The panel, started as Herdr starts it.
const startBoard = async () => {
  const cx = fakeCx();
  const board = Object.create(Board.prototype);
  Board.prototype.init.call(board, {}, cx);
  await settle(cx);
  return { board, cx };
};

// A copy opened as the confirm dialog: props {accept, overlay}.
const startDialog = (task) => {
  state.props = { accept: task, overlay: "ov1" };
  const board = Object.create(Board.prototype);
  Board.prototype.init.call(board, {}, fakeCx());
  return board;
};

const walk = (el) => {
  const out = [el];
  for (const [key, list] of Object.entries(el.calls)) {
    if (key !== "child" && key !== "children") continue;
    for (const args of list) {
      for (const arg of args) {
        if (arg && typeof arg === "object" && arg.calls) out.push(...walk(arg));
        else if (Array.isArray(arg)) for (const one of arg) if (one && one.calls) out.push(...walk(one));
      }
    }
  }
  return out;
};
const find = (el, id) => walk(el).find((one) => one.calls.id?.[0]?.[0] === id);
const texts = (el) => walk(el).flatMap((one) => (one.calls.child ?? []).flat()).filter((x) => typeof x === "string");

const ready = { id: "A-1", title: "Fix login", status: "ready" };

// Every linked machine is read with --on, temporary sandboxes aside; the first read is what
// tells the person a task needs them or is ready.
const listings = async (_command, _args, options) => options?.on === "mac"
  ? { code: 0, stdout: JSON.stringify([{ id: "M-1", title: "On the mac", status: "ready" }]), stderr: "" }
  : { code: 0, stdout: JSON.stringify([{ id: "A-1", title: "Here", status: "needs", asks: [{ id: "q", text: "Which port?", time: "t" }] }]), stderr: "" };
reset();
state.machines = JSON.stringify({ machines: [
  { name: "mac", state: "connected" },
  { name: "nas", state: "disconnected" },
  { name: "sandbox", state: "connected", temporary: true },
] });
state.exec = listings;
const first = await startBoard();
eq(calls.hc, [["machine", "ls", "--json"]], "linked machines come from hc machine ls");
eq(first.board.places.map((p) => p.name), [null, "mac", "nas"], "this computer and its linked machines");
eq(calls.exec.map((c) => [c.args, c.on]), [[["list", "--json"], null], [["list", "--json"], "mac"]], "each connected machine is read on itself");
eq(first.board.places[2].error, "Not connected.", "a machine that is not connected says one line, unasked");
eq(calls.notices.length, 2, "needs you and ready toast on the first read");
eq(calls.notices.map((n) => n.title).sort(), ["A-1 needs you", "M-1 on mac is ready"], "the toast titles");
eq(calls.notices.find((n) => n.title.startsWith("A-1"))?.body, "Which port?", "a need says its question");
ok(texts(first.board.render()).includes("Needs you"), "the panel lists the Needs you section");
eq(first.cx.timers.map((one) => one.ms), [2000, 10000], "it reads every 2 s and ticks every 10 s");

// The tick starts queued work on each machine that answered, and nowhere else.
calls.exec.length = 0;
first.cx.timers[1].fn(first.cx);
await tick();
eq(calls.exec.map((c) => [c.args, c.on]), [[["tick"], null], [["tick"], "mac"]], "tick runs on the machines that answered");

// Nothing new: no second toast.
calls.notices.length = 0;
first.board.refresh(first.cx);
await settle(first.cx);
eq(calls.notices.length, 0, "an unchanged task does not toast again");

// A machine out of reach keeps the keys of what it had: its tasks do not toast again when
// it answers.
state.exec = async (_command, _args, options) => options?.on === "mac" ? { code: 1, stdout: "", stderr: "no shp on mac\n" } : listings(_command, _args, options);
first.board.refresh(first.cx);
await settle(first.cx);
eq(first.board.places[1].error, "no shp on mac", "the failed machine says one line");
eq(calls.notices.length, 0, "a failed read toasts nothing");
calls.exec.length = 0;
first.cx.timers[1].fn(first.cx);
await tick();
eq(calls.exec.map((c) => c.on), [null], "and gets no tick");
state.exec = listings;
first.board.refresh(first.cx);
await settle(first.cx);
eq(calls.notices.length, 0, "recovery does not toast the same tasks again");

// A machine whose shp names a bad task file still lists the rest, still gets the tick, and
// toasts nothing from the partial listing.
state.exec = async (command, args, options) => options?.on === "mac"
  ? { code: 1, stdout: JSON.stringify([{ id: "M-2", title: "New on the mac", status: "ready" }]), stderr: "shp: M-1.md: bad header\n" }
  : listings(command, args, options);
first.board.refresh(first.cx);
await settle(first.cx);
eq(first.board.places[1].tasks.map((task) => task.id), ["M-2"], "the readable tasks still show");
eq(first.board.places[1].error, "shp: M-1.md: bad header", "beside the reason");
eq(calls.notices.length, 0, "a partial listing toasts nothing");
calls.exec.length = 0;
first.cx.timers[1].fn(first.cx);
await tick();
eq(calls.exec.map((c) => c.on), [null, "mac"], "and the machine still gets its tick");

// Without an answer from herdr-core, the machines already known stay on the board.
state.exec = listings;
state.hc = async () => ({ code: 1, stdout: "", stderr: "core is restarting" });
first.board.refresh(first.cx);
await settle(first.cx);
eq(first.board.places.map((p) => p.name), [null, "mac", "nas"], "a failed hc machine ls keeps the machines");
state.hc = null;

// A machine that never answers holds up only its own rows: this computer's tasks show and toast.
reset();
state.machines = JSON.stringify({ machines: [{ name: "mac", state: "connected" }] });
state.exec = async (command, args, options) => options?.on === "mac" ? new Promise(() => {}) : listings(command, args, options);
const stalled = fakeCx();
const slow = Object.create(Board.prototype);
Board.prototype.init.call(slow, {}, stalled);
for (let i = 0; i < 5; i++) await tick();
eq(slow.places[0].tasks.map((task) => task.id), ["A-1"], "this computer's tasks show while the mac is silent");
eq(calls.notices.map((n) => n.title), ["A-1 needs you"], "and toast");
calls.exec.length = 0;
slow.refresh(stalled);
for (let i = 0; i < 5; i++) await tick();
eq(calls.exec.map((c) => c.on), [null], "the next poll reads this computer again, not the silent mac");

// A tick still in flight is not started again for the same machine.
reset();
const tickReleases = [];
state.exec = async (_command, args) => args[0] === "tick" ? new Promise((resolve, reject) => tickReleases.push({ resolve, reject })) : listings(_command, args, { on: null });
const ticking = await startBoard();
const tickCount = () => calls.exec.filter((c) => c.args[0] === "tick").length;
calls.exec.length = 0;
ticking.cx.timers[1].fn(ticking.cx);
ticking.cx.timers[1].fn(ticking.cx);
await tick();
eq(tickCount(), 1, "a second tick waits for the first");
tickReleases[0].resolve({ code: 0, stdout: "", stderr: "" });
await tick();
ticking.cx.timers[1].fn(ticking.cx);
await tick();
eq(tickCount(), 2, "a tick runs again once the first finishes");
tickReleases[1].reject(new Error("tick failed"));
await tick();
ticking.cx.timers[1].fn(ticking.cx);
await tick();
eq(tickCount(), 3, "and again once the first fails");

// Accept asks first and runs nothing until the person says yes.
reset();
const { board } = await startBoard();
calls.exec.length = 0;
board.ask(ready);
eq(calls.overlays.length, 1, "Accept opens the confirm dialog");
eq(calls.overlays[0].kind, "dialog", "as a dialog");
eq(calls.overlays[0].props.accept, ready, "about that task");
eq(calls.exec.length, 0, "and runs no shp before the person confirms");

// One accept at a time, closed once it succeeds.
const dialog = startDialog(ready);
const releases = [];
state.exec = () => new Promise((done) => { releases.push(done); });
const accepting = fakeCx();
calls.exec.length = 0;
const yes = () => find(dialog.render(), "yes").calls.on_click[0][0];
yes()({}, accepting);
yes()({}, accepting);
await tick();
eq(calls.exec.length, 1, "a second click runs no second accept");
eq(dialog.busy, true, "accepting while it runs");
for (const release of releases) release({ code: 0, stdout: "", stderr: "" });
await settle(accepting);
eq(calls.closed, ["ov1"], "closes its dialog on success");

// A refusal frees the button and says why, and leaves the dialog open.
reset();
state.exec = async () => ({ code: 1, stdout: "", stderr: "needs a review round\n" });
const refused = startDialog(ready);
const refusedCx = fakeCx();
refused.accept(ready, refusedCx);
await settle(refusedCx);
eq(refused.busy, false, "a refusal frees the button");
eq(refused.error, "needs a review round", "and shows the reason");
eq(calls.closed.length, 0, "the dialog stays open to say it");

// A multi-line check failure shows which check failed, not its trailing line.
reset();
state.exec = async () => ({ code: 1, stdout: "", stderr: "shp: check go test ./... failed; A-1 stays ready:\nFAIL: TestX\nexit status 1\n" });
const checkFailed = startDialog(ready);
const checkCx = fakeCx();
checkFailed.accept(ready, checkCx);
await settle(checkCx);
eq(checkFailed.error, "shp: check go test ./... failed; A-1 stays ready", "the refusal leads with the failed check");

// Done starts collapsed with its count, and expands on click.
reset();
state.exec = async () => ({ code: 0, stdout: JSON.stringify([{ id: "D-1", title: "Old", status: "done" }, { id: "HMWL-100", title: "Long id", status: "done" }]), stderr: "" });
const { board: doneBoard } = await startBoard();
let rendered = doneBoard.render();
ok(!find(rendered, "task-here-D-1"), "done rows are hidden at first");
ok(texts(rendered).includes("2"), "the Done bar still shows its count");
const clickCx = fakeCx();
find(rendered, "section-done-here").calls.on_click[0][0]({}, clickCx);
eq(clickCx.notified, 1, "clicking the Done bar re-renders");
rendered = doneBoard.render();
ok(find(rendered, "task-here-HMWL-100"), "clicking the Done bar shows its rows");

// A machine that cannot be reached says so instead of throwing.
reset();
state.exec = async () => { throw new Error("mac is unreachable"); };
const unreachable = startDialog(ready);
const unreachableCx = fakeCx();
unreachable.accept(ready, unreachableCx);
await settle(unreachableCx);
eq(unreachable.busy, false, "an unreachable machine frees the button");
eq(unreachable.error, "mac is unreachable", "and shows the reason");

// A started task's row opens its space; Accept stops the click first.
reset();
state.spaces = [{ id: "s1", name: "A-1 · Fix login", machine: null }];
const { board: rows } = await startBoard();
const row = rows.row(ready, state.spaces, theme());
const open = row.calls.on_click?.[0]?.[0];
ok(Boolean(open), "a started task's row opens its space");
open({}, fakeCx());
eq(calls.runs, [{ name: "space.select", args: { id: "s1" } }], "selects that space");
const accept = find(row, "accept-here-A-1");
ok(Boolean(accept), "a ready row has Accept");
let stopped = false;
accept.calls.on_click[0][0]({}, { stop_propagation() { stopped = true; } });
ok(stopped, "Accept stops the click before the row opens its space");
eq(calls.runs.length, 1, "so Accept only opens the dialog");
eq(calls.overlays.at(-1).props.accept, ready, "the dialog is about that task");

// Nothing to open: the row is not clickable.
state.spaces = [];
const bare = rows.row({ id: "Z-9", title: "Not started", status: "ready" }, state.spaces, theme());
ok(!bare.calls.on_click, "a row with no space has no click");

// The keyboard works as in px-confirm: Esc cancels, Enter accepts.
reset();
const keyed = startDialog(ready);
const keys = keyed.render().calls.on_key_down[0][0];
const keyCx = fakeCx();
keys({ key: "escape" }, keyCx);
eq(calls.closed, ["ov1"], "Esc closes the dialog");
eq(calls.exec.length, 0, "and accepts nothing");
keys({ key: "enter" }, keyCx);
await settle(keyCx);
eq(calls.exec.map((c) => c.args), [["accept", "A-1", "--yes"]], "Enter accepts");

if (failed) process.exit(1);
console.log("board panel handlers hold");

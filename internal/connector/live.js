// Executed by the connector through the official `ego-browser nodejs` CLI.
// It attaches to a TaskSpace, streams viewport screenshots as chunked NDJSON,
// and applies human input read from a command file created by the connector.

const fs = await import("node:fs/promises");
const fsSync = await import("node:fs");
const CMD_FILE = __LIVE_CMD_FILE__;
const EVENT_FILE = __LIVE_EVENT_FILE__;
const WANT_SPACE = __LIVE_SPACE__;

function emit(value) {
  // The official ego-browser CLI buffers stdout until the script exits, so
  // live frames cannot be streamed through console.log in real time. Write
  // them to a sidecar file that the connector tails instead.
  fsSync.appendFileSync(EVENT_FILE, `${JSON.stringify(value)}\n`);
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function spaceRef(space) {
  return space.taskId || space.name || space.id;
}

async function chooseSpace() {
  const spaces = await listTaskSpaces();
  if (WANT_SPACE) {
    const key = String(WANT_SPACE);
    const found = spaces.find(
      (s) => s.name === key || String(s.id) === key || s.taskId === key
    );
    if (!found) throw new Error(`TaskSpace not found: ${key}`);
    return { space: found, created: false };
  }
  // Prefer the newest space handed off by an agent, then a kept agent space.
  const reversed = [...spaces].reverse();
  const found =
    reversed.find((s) => s.ownership === "agentDelegatedToUser") ||
    reversed.find((s) => s.createdBy === "agent" && s.ownership === "user") ||
    reversed.find((s) => s.ownership === "agent");
  if (found) return { space: found, created: false };
  return { space: { name: "relay-live" }, created: true };
}

async function enterSpace(choice) {
  if (choice.created) return await createTaskSpace("relay-live");
  const { space } = choice;
  const ref = spaceRef(space);
  if (space.ownership === "user") return await claimTaskSpace(ref);
  if (space.ownership === "agentDelegatedToUser") return await takeOverTaskSpace(ref);
  return await useTaskSpace(ref);
}

let task = null;
let page = null;
let owned = false;
let processed = 0;
let frameID = 0;
let lastError = "";

async function readCommands() {
  let text;
  try {
    text = await fs.readFile(CMD_FILE, "utf8");
  } catch {
    return [];
  }
  const parts = text.split("\n");
  if (!text.endsWith("\n")) parts.pop();
  if (parts.length && parts[parts.length - 1] === "") parts.pop();
  const commands = [];
  for (; processed < parts.length; processed++) {
    const line = parts[processed];
    if (!line.trim()) continue;
    try {
      commands.push(JSON.parse(line));
    } catch {
      // A write may still be in flight; the next round can retry, but a
      // complete malformed line is skipped by advancing the line cursor.
    }
  }
  return commands;
}

async function applyCommand(cmd) {
  switch (cmd.op) {
    case "click":
      await page.mouse.click(Number(cmd.x), Number(cmd.y), {
        label: "human takeover",
      });
      break;
    case "key":
      await page.keyboard.press(String(cmd.key));
      break;
    case "text":
      await page.keyboard.insertText(String(cmd.text || ""));
      break;
    case "paste":
      await page.keyboard.paste(String(cmd.text || ""));
      break;
    case "goto":
      await page.goto(String(cmd.url));
      break;
    case "reload":
      await page.reload();
      break;
    case "wheel":
      if (Number.isFinite(Number(cmd.x)) && Number.isFinite(Number(cmd.y))) {
        await page.mouse.move(Number(cmd.x), Number(cmd.y));
      }
      await page.mouse.wheel(Number(cmd.dx) || 0, Number(cmd.dy) || 0);
      break;
    default:
      emit({ type: "error", message: `unknown live command: ${cmd.op}` });
  }
}

async function main() {
  const choice = await chooseSpace();
  task = await enterSpace(choice);
  owned = true;
  try {
    page = task.userPage();
  } catch {
    page = null;
  }
  if (!page) {
    const pages = await task.pages();
    if (pages && pages.length) page = pages[0];
    else page = task.page("p1");
  }
  emit({
    type: "ready",
    space: task.name || String(task.spaceId),
    page: page.label || "",
  });

  for (;;) {
    const commands = await readCommands();
    let stop = false;
    for (const cmd of commands) {
      if (cmd.op === "stop") {
        stop = true;
        break;
      }
      try {
        await applyCommand(cmd);
      } catch (err) {
        emit({ type: "error", message: String(err) });
      }
    }
    if (stop) break;

    try {
      const viewport = await page.evaluate(() => ({
        width: window.innerWidth,
        height: window.innerHeight,
        title: document.title,
        url: location.href,
      }));
      const shot = await page.screenshot({ scale: "css" });
      const bytes = await fs.readFile(shot);
      await fs.unlink(shot).catch(() => {});
      const b64 = bytes.toString("base64");
      const id = ++frameID;
      emit({ type: "frame_start", id, viewport });
      const chunkSize = 48 * 1024;
      for (let i = 0; i < b64.length; i += chunkSize) {
        emit({
          type: "frame_chunk",
          id,
          data: b64.slice(i, i + chunkSize),
        });
      }
      emit({ type: "frame_end", id });
      lastError = "";
    } catch (err) {
      const message = String(err);
      if (message !== lastError) {
        lastError = message;
        emit({ type: "error", message });
      }
    }
    await sleep(250);
  }
}

try {
  await main();
} catch (err) {
  emit({ type: "error", message: String(err), fatal: true });
} finally {
  if (owned && task) {
    try {
      await task.handOff();
      emit({ type: "handoff" });
    } catch (err) {
      emit({ type: "error", message: `handOff: ${String(err)}` });
    }
  }
}

import assert from "node:assert/strict";
import { readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

const pluginDir = dirname(dirname(fileURLToPath(import.meta.url)));
const source = readFileSync(join(pluginDir, "ui/main.js"), "utf8");

class FakeEventTarget {
  constructor() {
    this.listeners = new Map();
  }

  addEventListener(type, listener) {
    const listeners = this.listeners.get(type) ?? [];
    listeners.push(listener);
    this.listeners.set(type, listeners);
  }

  dispatchEvent(event) {
    event.target ??= this;
    event.currentTarget = this;
    event.defaultPrevented ??= false;
    event.preventDefault ??= () => {
      event.defaultPrevented = true;
    };
    for (const listener of this.listeners.get(event.type) ?? []) listener(event);
    return !event.defaultPrevented;
  }
}

class FakeStyle {
  constructor() {
    this.values = new Map();
  }

  setProperty(name, value) {
    this.values.set(name, String(value));
  }

  getPropertyValue(name) {
    return this.values.get(name) ?? "";
  }
}

class FakeElement extends FakeEventTarget {
  constructor(tagName, ownerDocument) {
    super();
    this.tagName = tagName.toUpperCase();
    this.ownerDocument = ownerDocument;
    this.children = [];
    this.parentNode = null;
    this.attributes = new Map();
    this.dataset = {};
    this.style = new FakeStyle();
    this.className = "";
    this.id = "";
    this.value = "";
    this.text = "";
    this.hidden = false;
    this.disabled = false;
    this.selectionStart = 0;
    this.selectionEnd = 0;
  }

  append(...children) {
    for (const child of children) {
      child.parentNode = this;
      this.children.push(child);
    }
  }

  appendChild(child) {
    this.append(child);
    return child;
  }

  replaceChildren(...children) {
    for (const child of this.children) child.parentNode = null;
    this.children = [];
    this.append(...children);
  }

  set textContent(value) {
    this.children = [];
    this.text = String(value);
  }

  get textContent() {
    return this.text + this.children.map((child) => child.textContent).join("");
  }

  setAttribute(name, value) {
    this.attributes.set(name, String(value));
  }

  getAttribute(name) {
    return this.attributes.get(name) ?? null;
  }

  focus() {
    this.ownerDocument.activeElement = this;
    this.dispatchEvent({ type: "focus" });
  }

  blur() {
    if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = null;
    this.dispatchEvent({ type: "blur" });
  }

  select() {
    this.setSelectionRange(0, this.value.length);
  }

  setSelectionRange(start, end) {
    this.selectionStart = start;
    this.selectionEnd = end;
  }

  click() {
    if (!this.disabled) this.dispatchEvent({ type: "click" });
  }
}

class FakeDocument extends FakeEventTarget {
  constructor() {
    super();
    this.visibilityState = "visible";
    this.activeElement = null;
    this.documentElement = this.createElement("html");
    this.head = this.createElement("head");
    this.body = this.createElement("body");
    const root = this.createElement("div");
    root.id = "root";
    this.body.append(root);
    this.documentElement.append(this.head, this.body);
  }

  createElement(tagName) {
    return new FakeElement(tagName, this);
  }

  getElementById(id) {
    const visit = (element) => {
      if (element.id === id) return element;
      for (const child of element.children) {
        const match = visit(child);
        if (match) return match;
      }
      return null;
    };
    return visit(this.documentElement);
  }
}

function createTimers() {
  let now = 0;
  let sequence = 0;
  const scheduled = new Map();

  return {
    setTimeout(callback, delay = 0) {
      const id = ++sequence;
      scheduled.set(id, { callback, due: now + delay });
      return id;
    },
    clearTimeout(id) {
      scheduled.delete(id);
    },
    tick(milliseconds) {
      const target = now + milliseconds;
      while (true) {
        const next = [...scheduled.entries()]
          .filter(([, timer]) => timer.due <= target)
          .sort((a, b) => a[1].due - b[1].due || a[0] - b[0])[0];
        if (!next) break;
        const [id, timer] = next;
        scheduled.delete(id);
        now = timer.due;
        timer.callback();
      }
      now = target;
    },
  };
}

function createHarness(options = {}) {
  const document = new FakeDocument();
  const windowEvents = new FakeEventTarget();
  const timers = createTimers();
  let nextNoteId = 0;

  class FakeMessagePort extends FakeEventTarget {
    constructor() {
      super();
      this.sent = [];
      this.started = false;
    }

    start() {
      this.started = true;
    }

    postMessage(message) {
      this.sent.push(message);
      if (message.kind !== "action") return;
      queueMicrotask(() => {
        if (message.method === "GET") {
          const response = harness.getResponses.length > 0
            ? harness.getResponses.shift()
            : { status: 404, error: "not found" };
          this.onmessage?.({
            data: response.status === 200
              ? { id: message.id, ok: true, status: 200, data: { value: response.value } }
              : { id: message.id, ok: false, status: response.status, error: response.error },
          });
          return;
        }

        if (message.method === "PUT") {
          const failed = harness.putResponses.length > 0 ? harness.putResponses.shift() : false;
          this.onmessage?.({
            data: failed
              ? { id: message.id, ok: false, status: 500, error: "storage unavailable" }
              : { id: message.id, ok: true, status: 200, data: {} },
          });
        }
      });
    }
  }

  const harness = {
    document,
    timers,
    getResponses: options.getResponses ?? [
      options.storedValue === undefined
        ? { status: 404, error: "not found" }
        : { status: 200, value: options.storedValue },
    ],
    putResponses: [...(options.putResponses ?? [])],
    port: new FakeMessagePort(),
    requests(method) {
      return this.port.sent.filter((message) => message.kind === "action" && message.method === method);
    },
    element(id) {
      const element = document.getElementById(id);
      assert.ok(element, `missing element #${id}`);
      return element;
    },
    async settle() {
      for (let index = 0; index < 6; index += 1) {
        await new Promise((resolve) => setImmediate(resolve));
      }
    },
    dispatchWindow(type) {
      windowEvents.dispatchEvent({ type });
    },
  };

  const context = {
    console,
    document,
    TextEncoder,
    MessagePort: FakeMessagePort,
    __multicaPluginBridgePortV2: harness.port,
    crypto: { randomUUID: () => `note-${++nextNoteId}` },
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    addEventListener: windowEvents.addEventListener.bind(windowEvents),
  };
  context.globalThis = context;
  context.window = context;
  vm.createContext(context);
  vm.runInContext(source, context, { filename: "plugins/sticky-note/ui/main.js" });
  harness.context = context;
  return harness;
}

function edit(harness, value, caret = value.length) {
  const editor = harness.element("editor");
  editor.value = value;
  editor.setSelectionRange(caret, caret);
  editor.dispatchEvent({ type: "input" });
}

test("initializes one empty 主线 note on storage 404 and consumes the bridge port", async () => {
  const harness = createHarness();
  await harness.settle();

  assert.equal(harness.context.__multicaPluginBridgePortV2, undefined);
  assert.equal(harness.port.started, true);
  assert.equal(harness.element("tabs").children.length, 1);
  assert.equal(harness.element("tabs").children[0].textContent, "主线");
  assert.equal(harness.element("editor").value, "");
  assert.equal(harness.element("save-status").textContent, "已保存");
  assert.equal(harness.requests("GET")[0].path, "/storage/user/sticky-notes-v1");
  assert.equal(harness.requests("PUT").length, 0);
});

test("migrates legacy title/content/activeNoteId data and saves the v1 document", async () => {
  const legacy = JSON.stringify({
    activeNoteId: "legacy",
    notes: [{ id: "legacy", title: "旧便签", content: "- [ ] 旧任务" }],
  });
  const harness = createHarness({ storedValue: legacy });
  await harness.settle();

  assert.equal(harness.element("tabs").children[0].textContent, "旧便签");
  assert.equal(harness.element("editor").value, "- [ ] 旧任务");
  harness.timers.tick(499);
  assert.equal(harness.requests("PUT").length, 0);
  harness.timers.tick(1);
  await harness.settle();

  const writes = harness.requests("PUT");
  assert.equal(writes.length, 1);
  assert.deepEqual(JSON.parse(writes[0].body.value), {
    version: 1,
    activeId: "legacy",
    notes: [{ id: "legacy", name: "旧便签", text: "- [ ] 旧任务" }],
  });
});

test("adds, switches, renames, and deletes notes with an empty 主线 fallback", async () => {
  const harness = createHarness();
  await harness.settle();

  harness.element("add-note").click();
  assert.equal(harness.element("tabs").children.length, 2);
  assert.equal(harness.element("tabs").children[1].textContent, "便签 2");
  edit(harness, "第二张");

  harness.element("tabs").children[0].click();
  assert.equal(harness.element("editor").value, "");
  harness.element("rename-note").click();
  harness.element("rename-input").value = "工作";
  harness.element("save-name").click();
  assert.equal(harness.element("tabs").children[0].textContent, "工作");
  edit(harness, "第一张");

  harness.element("delete-note").click();
  assert.equal(harness.element("tabs").children.length, 1);
  assert.equal(harness.element("tabs").children[0].textContent, "便签 2");
  assert.equal(harness.element("editor").value, "第二张");

  harness.element("delete-note").click();
  assert.equal(harness.element("tabs").children.length, 1);
  assert.equal(harness.element("tabs").children[0].textContent, "主线");
  assert.equal(harness.element("editor").value, "");

  harness.dispatchWindow("pagehide");
  await harness.settle();
  const writes = harness.requests("PUT");
  const saved = JSON.parse(writes.at(-1).body.value);
  assert.equal(saved.notes.length, 1);
  assert.equal(saved.notes[0].name, "主线");
  assert.equal(saved.notes[0].text, "");
});

test("inserts checklist items and toggles the current line by button and shortcut", async () => {
  const harness = createHarness();
  await harness.settle();

  edit(harness, "- [ ] 写文档\n普通文本", 5);
  harness.element("toggle-task").click();
  assert.equal(harness.element("editor").value, "- [x] 写文档\n普通文本");

  const editor = harness.element("editor");
  editor.setSelectionRange(5, 5);
  editor.dispatchEvent({ type: "keydown", key: "Enter", ctrlKey: true });
  assert.equal(editor.value, "- [ ] 写文档\n普通文本");

  editor.setSelectionRange(editor.value.length, editor.value.length);
  harness.element("toggle-task").click();
  assert.equal(editor.value, "- [ ] 写文档\n- [ ] 普通文本");

  editor.setSelectionRange(editor.value.length, editor.value.length);
  harness.element("insert-task").click();
  assert.equal(editor.value, "- [ ] 写文档\n- [ ] 普通文本\n- [ ] ");
  assert.equal(editor.selectionStart, editor.value.length);
});

test("debounces saves and flushes immediately on blur, visibilitychange, and pagehide", async () => {
  const harness = createHarness();
  await harness.settle();

  edit(harness, "debounce");
  harness.timers.tick(499);
  assert.equal(harness.requests("PUT").length, 0);
  harness.timers.tick(1);
  await harness.settle();
  assert.equal(harness.requests("PUT").length, 1);
  assert.equal(harness.element("save-status").textContent, "已保存");

  edit(harness, "blur");
  harness.dispatchWindow("blur");
  assert.equal(harness.requests("PUT").length, 2);
  await harness.settle();

  edit(harness, "hidden");
  harness.document.visibilityState = "hidden";
  harness.document.dispatchEvent({ type: "visibilitychange" });
  assert.equal(harness.requests("PUT").length, 3);
  await harness.settle();

  edit(harness, "pagehide");
  harness.dispatchWindow("pagehide");
  assert.equal(harness.requests("PUT").length, 4);
  await harness.settle();
  assert.equal(JSON.parse(harness.requests("PUT").at(-1).body.value).notes[0].text, "pagehide");
});

test("surfaces storage failures and retries the latest document", async () => {
  const harness = createHarness({ putResponses: [true, false] });
  await harness.settle();

  edit(harness, "需要重试");
  harness.timers.tick(500);
  await harness.settle();
  assert.equal(harness.requests("PUT").length, 1);
  assert.equal(harness.element("save-status").textContent, "保存失败");
  assert.equal(harness.element("save-detail").textContent, "storage unavailable");
  assert.equal(harness.element("retry-save").hidden, false);

  harness.element("retry-save").click();
  await harness.settle();
  assert.equal(harness.requests("PUT").length, 2);
  assert.equal(harness.element("save-status").textContent, "已保存");
  assert.equal(harness.element("retry-save").hidden, true);
  assert.equal(
    harness.requests("PUT")[0].body.value,
    harness.requests("PUT")[1].body.value,
  );
});

test("applies every host theme token to the document root", async () => {
  const harness = createHarness();
  await harness.settle();
  const theme = {
    "--color-scheme": "dark",
    "--background": "#111111",
    "--foreground": "#eeeeee",
    "--surface": "#181818",
    "--surface-hover": "#222222",
    "--surface-selected": "#333333",
    "--muted": "#202020",
    "--muted-foreground": "#aaaaaa",
    "--border": "#444444",
    "--brand": "#8888ff",
    "--destructive": "#ff7777",
    "--radius": "8px",
  };

  harness.port.onmessage({ data: { kind: "theme", theme } });
  for (const [name, value] of Object.entries(theme)) {
    assert.equal(harness.document.documentElement.style.getPropertyValue(name), value);
  }
});

test("warns near the 100 KB limit and blocks an oversized PUT with a friendly error", async () => {
  const harness = createHarness();
  await harness.settle();

  edit(harness, "a".repeat(90 * 1024));
  assert.match(harness.element("capacity-warning").textContent, /接近 100 KB/);
  harness.timers.tick(500);
  await harness.settle();
  assert.equal(harness.requests("PUT").length, 1);

  edit(harness, "a".repeat(100 * 1024));
  assert.match(harness.element("capacity-warning").textContent, /已超过 100 KB/);
  harness.timers.tick(500);
  await harness.settle();
  assert.equal(harness.requests("PUT").length, 1);
  assert.equal(harness.element("save-status").textContent, "保存失败");
  assert.match(harness.element("save-detail").textContent, /超过 100 KB/);
});

test("keeps content disabled after a read failure and retries loading", async () => {
  const harness = createHarness({
    getResponses: [
      { status: 500, error: "read unavailable" },
      { status: 404, error: "not found" },
    ],
  });
  await harness.settle();
  assert.equal(harness.element("save-status").textContent, "读取失败");
  assert.equal(harness.element("editor").disabled, true);
  assert.equal(harness.element("retry-save").hidden, false);

  harness.element("retry-save").click();
  await harness.settle();
  assert.equal(harness.element("save-status").textContent, "已保存");
  assert.equal(harness.element("editor").disabled, false);
  assert.equal(harness.element("tabs").children[0].textContent, "主线");
});

test("manifest declares the minimal sidebar surface and the bundle entry is a classic script", () => {
  const manifest = JSON.parse(readFileSync(join(pluginDir, "multica.plugin.json"), "utf8"));
  assert.equal(manifest.manifest_version, 1);
  assert.equal(manifest.key, "lviylab.sticky-note");
  assert.equal(manifest.version, "1.0.0");
  assert.deepEqual(manifest.scopes, ["storage:user"]);
  assert.deepEqual(manifest.contributes.surfaces, [
    {
      key: "note",
      type: "sidebar_panel",
      name: "便签",
      entry: "ui/main.js",
      platforms: ["web", "desktop"],
    },
  ]);
  assert.doesNotThrow(() => new vm.Script(source));
  assert.ok(statSync(join(pluginDir, "ui/main.js")).size <= 1024 * 1024);
});

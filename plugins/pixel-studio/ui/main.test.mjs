import assert from "node:assert/strict";
import { readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

const pluginDir = dirname(dirname(fileURLToPath(import.meta.url)));
const source = readFileSync(join(pluginDir, "ui/main.js"), "utf8");

const agentsFixture = [
  { id: "a1", name: "兔兔", avatar_url: "https://example.com/tu.webp" },
  { id: "a2", name: "岛村", avatar_url: "emoji:🔥" },
  { id: "a3", name: "桃金娘", avatar_url: "" },
  { id: "a4", name: "大肥鱼", avatar_url: "" },
];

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

class FakeClassList {
  constructor(element) {
    this.element = element;
  }

  names() {
    return this.element.className.split(/\s+/).filter(Boolean);
  }

  contains(name) {
    return this.names().includes(name);
  }

  toggle(name, force) {
    const names = new Set(this.names());
    const enabled = force === undefined ? !names.has(name) : Boolean(force);
    if (enabled) names.add(name);
    else names.delete(name);
    this.element.className = [...names].join(" ");
    return enabled;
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
    this.classList = new FakeClassList(this);
    this.className = "";
    this.id = "";
    this.value = "";
    this.text = "";
    this.hidden = false;
    this.disabled = false;
    this.files = [];
    this.src = "";
    this.alt = "";
  }

  append(...children) {
    for (const child of children) {
      assert.ok(child instanceof FakeElement, "fake DOM only expects element children");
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

  click() {
    if (!this.disabled) this.dispatchEvent({ type: "click", target: this });
  }
}

class FakeCanvas extends FakeElement {
  constructor(ownerDocument) {
    super("canvas", ownerDocument);
    this.width = 0;
    this.height = 0;
    this.drawOps = 0;
    const countOp = () => {
      this.drawOps += 1;
    };
    this.context = {
      imageSmoothingEnabled: true,
      fillStyle: "",
      strokeStyle: "",
      lineWidth: 1,
      lineJoin: "miter",
      lineCap: "butt",
      font: "",
      textAlign: "left",
      textBaseline: "alphabetic",
      globalAlpha: 1,
      save: countOp,
      restore: countOp,
      setTransform: countOp,
      translate: countOp,
      scale: countOp,
      clearRect: countOp,
      fillRect: countOp,
      strokeRect: countOp,
      beginPath: countOp,
      closePath: countOp,
      moveTo: countOp,
      lineTo: countOp,
      arc: countOp,
      ellipse: countOp,
      roundRect: countOp,
      quadraticCurveTo: countOp,
      fill: countOp,
      stroke: countOp,
      clip: countOp,
      fillText: countOp,
      strokeText: countOp,
      measureText: (text) => ({ width: String(text || "").length * 7 }),
      createLinearGradient: () => ({ addColorStop: () => {} }),
      createRadialGradient: () => ({ addColorStop: () => {} }),
      drawImage: (...args) => {
        this.drawOps += 1;
        this.lastDraw = args;
      },
    };
    ownerDocument.canvases.push(this);
  }

  getBoundingClientRect() {
    return { left: 0, top: 0, width: 640, height: 404 };
  }

  getContext(type) {
    assert.equal(type, "2d");
    return this.context;
  }

  toDataURL(type) {
    assert.equal(type, "image/png");
    return this.ownerDocument.uploadDataUri;
  }
}

class FakeDocument extends FakeEventTarget {
  constructor(options) {
    super();
    this.hidden = false;
    this.visibilityState = "visible";
    this.activeElement = null;
    this.uploadDataUri = options.uploadDataUri ?? "data:image/png;base64,UElYRUw2NA==";
    this.canvases = [];
    this.documentElement = this.createElement("html");
    this.head = this.createElement("head");
    this.body = this.createElement("body");
    const root = this.createElement("div");
    root.id = "root";
    this.body.append(root);
    this.documentElement.append(this.head, this.body);
  }

  createElement(tagName) {
    return tagName.toLowerCase() === "canvas" ? new FakeCanvas(this) : new FakeElement(tagName, this);
  }

  getElementById(id) {
    return find(this.documentElement, (element) => element.id === id);
  }
}

function find(root, predicate) {
  if (predicate(root)) return root;
  for (const child of root.children ?? []) {
    const match = find(child, predicate);
    if (match) return match;
  }
  return null;
}

function findAll(root, predicate, matches = []) {
  if (predicate(root)) matches.push(root);
  for (const child of root.children ?? []) findAll(child, predicate, matches);
  return matches;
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

function runningTask(overrides = {}) {
  return {
    id: "task-running",
    agent_id: "a1",
    issue_id: "i1",
    status: "running",
    started_at: new Date(Date.now() - 65_000).toISOString(),
    created_at: new Date(Date.now() - 70_000).toISOString(),
    ...overrides,
  };
}

function issueFixture(overrides = {}) {
  return {
    id: "i1",
    identifier: "LVIY-101",
    title: "像素工作室",
    status: "in_progress",
    priority: "medium",
    assignee_type: "agent",
    assignee_id: "a1",
    participant_agent_ids: ["a1", "a2", "a3"],
    ...overrides,
  };
}

function createHarness(options = {}) {
  const document = new FakeDocument(options);
  const windowEvents = new FakeEventTarget();
  const timers = createTimers();

  class FakeFileReader {
    readAsDataURL(file) {
      queueMicrotask(() => {
        this.result = file.dataUri;
        this.onload?.();
      });
    }
  }

  class FakeImage {
    constructor() {
      this.naturalWidth = 320;
      this.naturalHeight = 180;
    }

    set src(value) {
      this.currentSrc = value;
      queueMicrotask(() => this.onload?.());
    }
  }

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
        let response;
        if (message.method === "GET" && message.path === "/agents") {
          response = { ok: true, data: { agents: harness.agents } };
        } else if (message.method === "GET" && message.path === "/tasks/active") {
          response = { ok: true, data: { tasks: harness.tasks, issues: harness.issues } };
        } else if (message.method === "GET" && message.path === "/storage/workspace/pixel-avatars-v1") {
          response = harness.storedValue === undefined
            ? { ok: false, status: 404, error: "not found" }
            : { ok: true, data: { value: harness.storedValue } };
        } else if (message.method === "PUT" && message.path === "/storage/workspace/pixel-avatars-v1") {
          if (harness.failPut) response = { ok: false, status: 500, error: "storage unavailable" };
          else {
            harness.storedValue = message.body.value;
            response = { ok: true, data: {} };
          }
        } else {
          response = { ok: false, status: 404, error: "unexpected request" };
        }
        this.onmessage?.({ data: { id: message.id, status: response.ok ? 200 : response.status, ...response } });
      });
    }
  }

  const harness = {
    document,
    timers,
    agents: options.agents ?? agentsFixture,
    tasks: options.tasks ?? [],
    issues: options.issues ?? [],
    storedValue: options.storedValue,
    failPut: false,
    port: new FakeMessagePort(),
    requests(method, path) {
      return this.port.sent.filter((message) => message.kind === "action"
        && message.method === method
        && (!path || message.path === path));
    },
    element(id) {
      const element = document.getElementById(id);
      assert.ok(element, `missing element #${id}`);
      return element;
    },
    find(predicate) {
      return find(document.documentElement, predicate);
    },
    findAll(predicate) {
      return findAll(document.documentElement, predicate);
    },
    room(issueId) {
      return this.find((element) => element.dataset.issueId === issueId && element.tagName === "ARTICLE");
    },
    agentButton(agentId) {
      const button = this.find((element) => element.tagName === "BUTTON" && element.dataset.agentId === agentId);
      assert.ok(button, `missing Agent button ${agentId}`);
      return button;
    },
    sprite(agentId) {
      const sprite = this.find((element) => element.tagName === "IMG" && element.dataset.agentId === agentId);
      assert.ok(sprite, `missing Agent sprite ${agentId}`);
      return sprite;
    },
    async settle() {
      for (let index = 0; index < 8; index += 1) {
        await new Promise((resolve) => setImmediate(resolve));
      }
    },
  };

  const builtinBlockPattern =
    /(\/\* __BUILTIN_PIXEL_AVATARS_START__ \*\/\s*const BUILTIN_PIXEL_AVATARS = )([\s\S]*?)(;\s*\/\* __BUILTIN_PIXEL_AVATARS_END__ \*\/)/;
  const entrySource = options.builtinAvatars
    ? source.replace(builtinBlockPattern, `$1${JSON.stringify(options.builtinAvatars)}$3`)
    : source;
  const context = {
    console,
    document,
    TextEncoder,
    MessagePort: FakeMessagePort,
    FileReader: FakeFileReader,
    Image: FakeImage,
    __multicaPluginBridgePortV2: harness.port,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    addEventListener: windowEvents.addEventListener.bind(windowEvents),
  };
  context.globalThis = context;
  context.window = context;
  vm.createContext(context);
  vm.runInContext(entrySource, context, { filename: "plugins/pixel-studio/ui/main.js" });
  harness.context = context;
  return harness;
}

test("manifest declares the workspace surface and entry remains a classic script", () => {
  const manifest = JSON.parse(readFileSync(join(pluginDir, "multica.plugin.json"), "utf8"));
  assert.equal(manifest.manifest_version, 1);
  assert.equal(manifest.key, "lviylab.pixel-studio");
  assert.equal(manifest.name, "工作室");
  assert.equal(manifest.version, "2.0.1");
  assert.deepEqual(manifest.author, { name: "lviylab" });
  assert.deepEqual(manifest.scopes, ["tasks:read", "issues:read", "agents:read", "storage:workspace"]);
  assert.deepEqual(manifest.contributes.surfaces, [
    {
      key: "studio",
      type: "workspace_page",
      name: "工作室",
      icon: "gamepad",
      entry: "ui/main.js",
      platforms: ["web", "desktop"],
    },
  ]);
  const builtinMatch = source.match(
    /\/\* __BUILTIN_PIXEL_AVATARS_START__ \*\/\s*const BUILTIN_PIXEL_AVATARS = ([\s\S]*?);\s*\/\* __BUILTIN_PIXEL_AVATARS_END__ \*\//,
  );
  assert.ok(builtinMatch, "BUILTIN_PIXEL_AVATARS marker block must exist");
  const builtin = JSON.parse(builtinMatch[1]);
  assert.equal(typeof builtin, "object");
  assert.ok(Object.keys(builtin).length >= 10, "expected bundled Gemini pixel sprites");
  for (const uri of Object.values(builtin)) {
    assert.match(uri, /^data:image\/png;base64,/);
  }
  assert.doesNotThrow(() => new vm.Script(source));
  assert.ok(statSync(join(pluginDir, "ui/main.js")).size <= 1024 * 1024);
});

test("consumes the bridge, loads all read APIs, and renders the running-only empty lounge", async () => {
  const harness = createHarness();
  await harness.settle();

  assert.equal(harness.context.__multicaPluginBridgePortV2, undefined);
  assert.equal(harness.port.started, true);
  assert.deepEqual(harness.requests("GET", "/agents").length, 1);
  assert.deepEqual(harness.requests("GET", "/tasks/active").length, 1);
  assert.deepEqual(harness.requests("GET", "/storage/workspace/pixel-avatars-v1").length, 1);
  assert.equal(harness.element("stat-rooms").textContent, "0");
  assert.equal(harness.element("stat-working").textContent, "0");
  assert.equal(harness.element("stat-participants").textContent, "0");
  assert.equal(harness.element("empty-state").hidden, false);
  assert.match(harness.element("empty-state").textContent, /当前没有运行中的 Agent/);
  assert.equal(harness.element("rooms").hidden, true);
});

test("groups running, queued, and participant Agents by Issue and computes HUD stats", async () => {
  const harness = createHarness({
    tasks: [
      runningTask(),
      runningTask({ id: "task-queued", agent_id: "a2", status: "queued", started_at: null }),
      runningTask({ id: "task-other", agent_id: "a4", issue_id: "i2", status: "dispatched" }),
    ],
    issues: [
      issueFixture(),
      issueFixture({ id: "i2", identifier: "LVIY-102", title: "排队任务", participant_agent_ids: ["a4"] }),
    ],
  });
  await harness.settle();

  assert.ok(harness.room("i1"));
  assert.equal(harness.room("i1").dataset.renderer, "iso-2.5d");
  assert.ok(harness.find((element) => element.tagName === "CANVAS" && element.classList.contains("iso-canvas")));
  assert.equal(harness.room("i2"), null);
  assert.equal(harness.agentButton("a1").dataset.status, "running");
  assert.equal(harness.agentButton("a2").dataset.status, "queued");
  assert.equal(harness.agentButton("a3").dataset.status, "participant");
  assert.equal(harness.element("stat-rooms").textContent, "1");
  assert.equal(harness.element("stat-working").textContent, "1");
  assert.equal(harness.element("stat-participants").textContent, "2");
  assert.match(harness.room("i1").textContent, /⚡ 工作中/);
  assert.match(harness.room("i1").textContent, /⏳ 排队/);
  assert.match(harness.room("i1").textContent, /💬 参与/);
});

test("filter reveals queued-only rooms and density switches compact layout", async () => {
  const harness = createHarness({
    tasks: [runningTask({ status: "queued", started_at: null })],
    issues: [issueFixture()],
  });
  await harness.settle();
  assert.equal(harness.element("empty-state").hidden, false);

  harness.element("filter-toggle").click();
  assert.equal(harness.element("filter-toggle").textContent, "含排队中");
  assert.equal(harness.element("filter-toggle").getAttribute("aria-pressed"), "true");
  assert.ok(harness.room("i1"));
  assert.equal(harness.agentButton("a1").dataset.status, "queued");
  assert.equal(harness.element("empty-state").hidden, true);

  harness.element("density-toggle").click();
  assert.equal(harness.element("density-toggle").textContent, "密度：紧凑");
  assert.equal(harness.element("app").classList.contains("compact"), true);
  harness.element("density-toggle").click();
  assert.equal(harness.element("app").classList.contains("compact"), false);
});

test("room button emits only the constrained ui.navigate message with the Issue identifier", async () => {
  const harness = createHarness({ tasks: [runningTask()], issues: [issueFixture()] });
  await harness.settle();

  const open = harness.find((element) => element.classList.contains("open-task"));
  open.click();
  const navigation = harness.port.sent.filter((message) => message.kind === "ui.navigate");
  assert.equal(navigation.length, 1);
  assert.equal(navigation[0].issueRef, "LVIY-101");
  assert.ok(navigation[0].id);
  assert.equal("url" in navigation[0], false);
});

test("avatar resolution prefers storage, then built-in sprites, then deterministic fallback with emoji badge", async () => {
  const custom = "data:image/png;base64,Q1VTVE9N";
  const builtinOne = "data:image/png;base64,QlVJTFRJTjE=";
  const builtinTwo = "data:image/png;base64,QlVJTFRJTjI=";
  const options = {
    tasks: [runningTask(), runningTask({ id: "t2", agent_id: "a2" }), runningTask({ id: "t3", agent_id: "a3" })],
    issues: [issueFixture()],
    builtinAvatars: { a1: builtinOne, a2: builtinTwo },
    storedValue: JSON.stringify({ version: 1, avatars: { a1: custom } }),
  };
  const harness = createHarness(options);
  await harness.settle();

  assert.equal(harness.sprite("a1").dataset.avatarSource, "custom");
  assert.equal(harness.sprite("a1").src, custom);
  assert.equal(harness.sprite("a2").dataset.avatarSource, "builtin");
  assert.equal(harness.sprite("a2").src, builtinTwo);
  assert.equal(harness.sprite("a3").dataset.avatarSource, "fallback");
  assert.match(harness.sprite("a3").src, /^data:image\/svg\+xml/);
  assert.ok(harness.find((element) => element.classList.contains("emoji-badge") && element.textContent === "🔥"));

  const second = createHarness(options);
  await second.settle();
  assert.equal(second.sprite("a3").src, harness.sprite("a3").src);
});

test("clicking an Agent uploads a pixelated 64×64 PNG through workspace storage", async () => {
  const harness = createHarness({ tasks: [runningTask()], issues: [issueFixture()] });
  await harness.settle();
  harness.agentButton("a1").click();
  assert.equal(harness.element("agent-modal").hidden, false);
  assert.equal(harness.element("agent-name").textContent, "兔兔");
  assert.match(harness.element("agent-status").textContent, /工作中/);

  harness.element("avatar-file").files = [{ type: "image/png", dataUri: "data:image/png;base64,U09VUkNF" }];
  harness.element("avatar-file").dispatchEvent({ type: "change" });
  await harness.settle();

  const writes = harness.requests("PUT", "/storage/workspace/pixel-avatars-v1");
  assert.equal(writes.length, 1);
  const saved = JSON.parse(writes[0].body.value);
  assert.equal(saved.version, 1);
  assert.equal(saved.avatars.a1, "data:image/png;base64,UElYRUw2NA==");
  assert.equal(harness.document.canvases.at(-1).width, 64);
  assert.equal(harness.document.canvases.at(-1).height, 64);
  assert.equal(harness.document.canvases.at(-1).context.imageSmoothingEnabled, false);
  assert.equal(harness.sprite("a1").dataset.avatarSource, "custom");
  assert.match(harness.element("avatar-message").textContent, /已保存/);
});

test("reset removes only the selected workspace avatar override", async () => {
  const customOne = "data:image/png;base64,Q1VTVE9NMQ==";
  const customTwo = "data:image/png;base64,Q1VTVE9NMg==";
  const harness = createHarness({
    tasks: [runningTask()],
    issues: [issueFixture()],
    storedValue: JSON.stringify({ version: 1, avatars: { a1: customOne, a2: customTwo } }),
  });
  await harness.settle();
  harness.agentButton("a1").click();
  assert.equal(harness.element("reset-avatar").disabled, false);
  harness.element("reset-avatar").click();
  await harness.settle();

  const writes = harness.requests("PUT", "/storage/workspace/pixel-avatars-v1");
  assert.equal(writes.length, 1);
  assert.deepEqual(JSON.parse(writes[0].body.value), { version: 1, avatars: { a2: customTwo } });
  assert.equal(harness.sprite("a1").dataset.avatarSource, "fallback");
  assert.match(harness.element("avatar-message").textContent, /已恢复默认/);
});

test("rejects an avatar document at 90 KB before it can exceed the storage key limit", async () => {
  const harness = createHarness({
    tasks: [runningTask()],
    issues: [issueFixture()],
    uploadDataUri: `data:image/png;base64,${"a".repeat(90 * 1024)}`,
  });
  await harness.settle();
  harness.agentButton("a1").click();
  harness.element("avatar-file").files = [{ type: "image/png", dataUri: "data:image/png;base64,U09VUkNF" }];
  harness.element("avatar-file").dispatchEvent({ type: "change" });
  await harness.settle();

  assert.equal(harness.requests("PUT").length, 0);
  assert.match(harness.element("avatar-message").textContent, /100 KB/);
  assert.equal(harness.sprite("a1").dataset.avatarSource, "fallback");
});

test("polls every three seconds only while visible and refreshes immediately on return", async () => {
  const harness = createHarness();
  await harness.settle();
  assert.equal(harness.requests("GET", "/tasks/active").length, 1);

  harness.timers.tick(2999);
  assert.equal(harness.requests("GET", "/tasks/active").length, 1);
  harness.timers.tick(1);
  await harness.settle();
  assert.equal(harness.requests("GET", "/tasks/active").length, 2);

  harness.document.hidden = true;
  harness.document.visibilityState = "hidden";
  harness.document.dispatchEvent({ type: "visibilitychange" });
  harness.timers.tick(9000);
  await harness.settle();
  assert.equal(harness.requests("GET", "/tasks/active").length, 2);

  harness.document.hidden = false;
  harness.document.visibilityState = "visible";
  harness.document.dispatchEvent({ type: "visibilitychange" });
  await harness.settle();
  assert.equal(harness.requests("GET", "/tasks/active").length, 3);
});

test("applies host theme tokens to the document root", async () => {
  const harness = createHarness();
  await harness.settle();
  const theme = { "--background": "#101020", "--foreground": "#f0e0c0", "--brand": "#776ab7" };
  harness.port.onmessage({ data: { kind: "theme", theme } });
  for (const [name, value] of Object.entries(theme)) {
    assert.equal(harness.document.documentElement.style.getPropertyValue(name), value);
  }
});

test("avatar upload survives modal close during async pixelation without throwing", async () => {
  const harness = createHarness({ tasks: [runningTask()], issues: [issueFixture()] });
  await harness.settle();
  harness.agentButton("a1").click();
  harness.element("avatar-file").files = [{ type: "image/png", dataUri: "data:image/png;base64,U09VUkNF" }];
  harness.element("avatar-file").dispatchEvent({ type: "change" });
  // Close modal synchronously before FileReader/Image finishes pixelating.
  harness.element("close-agent").click();
  await harness.settle();

  const writes = harness.requests("PUT", "/storage/workspace/pixel-avatars-v1");
  assert.equal(writes.length, 1);
  const saved = JSON.parse(writes[0].body.value);
  assert.equal(saved.avatars.a1, "data:image/png;base64,UElYRUw2NA==");
});

test("renders full 2.5D isometric voxel diorama on active rooms and empty lounge", async () => {
  const active = createHarness({
    tasks: [runningTask({ agent_id: "a1" }), runningTask({ id: "t2", agent_id: "a2", status: "queued" })],
    issues: [issueFixture({ assignee_id: "a3" })],
  });
  await active.settle();
  const roomCanvases = active.document.canvases.filter((c) => c.className.includes("iso-canvas"));
  assert.equal(roomCanvases.length, 1);
  assert.ok(roomCanvases[0].drawOps > 200, `expected >200 2.5D drawOps, got ${roomCanvases[0].drawOps}`);

  const empty = createHarness({ tasks: [], issues: [] });
  await empty.settle();
  const loungeCanvases = empty.document.canvases.filter((c) => c.className.includes("empty-diorama"));
  assert.equal(loungeCanvases.length, 1);
  assert.ok(loungeCanvases[0].drawOps > 120, `expected >120 lounge 2.5D drawOps, got ${loungeCanvases[0].drawOps}`);

  const styleText = active.document.head.children.map((n) => n.textContent || "").join("\n");
  assert.match(styleText, /\.rooms\s*\{[^}]*auto-fill[^}]*360px/);
  assert.match(styleText, /\.room\s*\{[^}]*max-width:\s*360px/);
});

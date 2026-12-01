(() => {
  "use strict";

  const STORAGE_PATH = "/storage/user/sticky-notes-v1";
  const STORAGE_LIMIT_BYTES = 100 * 1024;
  const STORAGE_WARNING_BYTES = 90 * 1024;
  const SAVE_DELAY_MS = 500;
  const DEFAULT_NOTE_NAME = "主线";

  const port = globalThis.__multicaPluginBridgePortV2;
  delete globalThis.__multicaPluginBridgePortV2;
  if (!(port instanceof MessagePort)) throw new Error("Multica surface bridge is unavailable");

  const pending = new Map();
  const ui = {};
  let sequence = 0;
  let noteSequence = 0;
  let documentState = createDefaultDocument();
  let loaded = false;
  let loadFailed = false;
  let loadError = "";
  let revision = 0;
  let savedRevision = 0;
  let saveTimer = null;
  let pendingSave = null;
  let inFlightRevision = -1;
  let saveRunning = false;
  let drainPromise = Promise.resolve();
  let saveFailed = false;
  let saveError = "";

  port.onmessage = (message) => {
    const payload = message.data;
    if (payload?.kind === "theme") {
      applyTheme(payload.theme);
      return;
    }
    const entry = pending.get(payload?.id);
    if (!entry) return;
    pending.delete(payload.id);
    if (payload.ok) entry.resolve(payload.data);
    else entry.reject(Object.assign(new Error(payload.error), { status: payload.status }));
  };
  port.start();

  installStyles();
  buildUI();
  bindEvents();
  renderAll();
  void loadDocument();

  function call(method, path, body) {
    const id = `r${++sequence}`;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      port.postMessage({ id, kind: "action", method, path, body });
    });
  }

  function applyTheme(theme) {
    for (const [name, value] of Object.entries(theme ?? {})) {
      document.documentElement.style.setProperty(name, value);
    }
  }

  function makeId() {
    if (globalThis.crypto?.randomUUID) return globalThis.crypto.randomUUID();
    noteSequence += 1;
    return `note-${Date.now().toString(36)}-${noteSequence}`;
  }

  function createNote(name, text = "") {
    return { id: makeId(), name, text };
  }

  function createDefaultDocument() {
    const note = createNote(DEFAULT_NOTE_NAME);
    return { version: 1, activeId: note.id, notes: [note] };
  }

  function normalizeDocument(input) {
    if (typeof input === "string") {
      const note = createNote(DEFAULT_NOTE_NAME, input);
      return { version: 1, activeId: note.id, notes: [note] };
    }

    const source = Array.isArray(input) ? { notes: input } : input;
    const rawNotes = Array.isArray(source?.notes)
      ? source.notes
      : source && typeof source === "object"
        ? [source]
        : [];
    const seenIds = new Set();
    const notes = [];

    for (let index = 0; index < rawNotes.length; index += 1) {
      const raw = rawNotes[index];
      if (!raw || typeof raw !== "object" || Array.isArray(raw)) continue;
      let id = typeof raw.id === "string" && raw.id.trim() ? raw.id : makeId();
      while (seenIds.has(id)) id = makeId();
      seenIds.add(id);
      const fallbackName = `便签 ${index + 1}`;
      const rawName = typeof raw.name === "string" ? raw.name : raw.title;
      const name = typeof rawName === "string" && rawName.trim() ? rawName.trim() : fallbackName;
      const text = typeof raw.text === "string" ? raw.text : typeof raw.content === "string" ? raw.content : "";
      notes.push({ id, name, text });
    }

    if (notes.length === 0) return createDefaultDocument();
    const requestedActiveId = source?.activeId ?? source?.activeNoteId;
    const activeId = notes.some((note) => note.id === requestedActiveId) ? requestedActiveId : notes[0].id;
    return { version: 1, activeId, notes };
  }

  function readStoredDocument(raw) {
    if (raw === undefined || raw === null || raw === "") {
      return { document: createDefaultDocument(), migrated: false };
    }

    let parsed = raw;
    if (typeof raw === "string") {
      try {
        parsed = JSON.parse(raw);
      } catch {
        parsed = raw;
      }
    }
    const normalized = normalizeDocument(parsed);
    let migrated = true;
    try {
      migrated = JSON.stringify(parsed) !== JSON.stringify(normalized);
    } catch {
      // An unusual host response still gets a safe, editable default document.
    }
    return { document: normalized, migrated };
  }

  function activeNote() {
    let note = documentState.notes.find((candidate) => candidate.id === documentState.activeId);
    if (!note) {
      note = documentState.notes[0];
      documentState.activeId = note.id;
    }
    return note;
  }

  async function loadDocument() {
    loaded = false;
    loadFailed = false;
    loadError = "";
    saveFailed = false;
    saveError = "";
    clearSaveTimer();
    setControlsDisabled(true);
    updateSaveState();

    try {
      const stored = await call("GET", STORAGE_PATH);
      const result = readStoredDocument(stored?.value);
      documentState = result.document;
      loaded = true;
      savedRevision = revision;
      renderAll();
      if (result.migrated) markDirty();
    } catch (error) {
      if (error.status === 404) {
        documentState = createDefaultDocument();
        loaded = true;
        savedRevision = revision;
        renderAll();
      } else {
        loadFailed = true;
        loadError = error.message || "无法读取便签，请重试。";
        setControlsDisabled(true);
        updateSaveState();
      }
    }
  }

  function markDirty() {
    if (!loaded || loadFailed) return;
    revision += 1;
    saveFailed = false;
    saveError = "";
    clearSaveTimer();
    saveTimer = setTimeout(() => {
      saveTimer = null;
      void flushSave();
    }, SAVE_DELAY_MS);
    updateStats();
    updateSaveState();
  }

  function clearSaveTimer() {
    if (saveTimer !== null) clearTimeout(saveTimer);
    saveTimer = null;
  }

  function flushSave() {
    if (!loaded || loadFailed) return drainPromise;
    clearSaveTimer();

    if (saveFailed || savedRevision !== revision) {
      if (pendingSave?.revision !== revision && inFlightRevision !== revision) {
        pendingSave = { revision, value: JSON.stringify(documentState) };
      }
    }

    if (pendingSave && !saveRunning) {
      saveRunning = true;
      drainPromise = drainSaves();
    }
    updateSaveState();
    return drainPromise;
  }

  async function drainSaves() {
    try {
      while (pendingSave) {
        const job = pendingSave;
        pendingSave = null;
        inFlightRevision = job.revision;
        saveFailed = false;
        saveError = "";
        updateSaveState();

        if (byteLength(job.value) > STORAGE_LIMIT_BYTES) {
          saveFailed = true;
          saveError = "内容超过 100 KB 上限，请删减后再试。";
        } else {
          try {
            await call("PUT", STORAGE_PATH, { value: job.value });
            savedRevision = Math.max(savedRevision, job.revision);
          } catch (error) {
            saveFailed = true;
            saveError = error.message || "无法保存便签，请重试。";
          }
        }

        inFlightRevision = -1;
        updateStats();
        updateSaveState();
      }
    } finally {
      inFlightRevision = -1;
      saveRunning = false;
      updateSaveState();
    }
  }

  function updateSaveState() {
    let label = "已保存";
    let detail = "";
    let showRetry = false;

    if (loadFailed) {
      label = "读取失败";
      detail = loadError;
      showRetry = true;
    } else if (!loaded) {
      label = "加载中...";
    } else if (saveFailed) {
      label = "保存失败";
      detail = saveError;
      showRetry = true;
    } else if (saveRunning || pendingSave || savedRevision !== revision) {
      label = "保存中...";
    }

    ui.saveStatus.textContent = label;
    ui.saveDetail.textContent = detail;
    ui.saveDetail.title = detail;
    ui.retry.hidden = !showRetry;
  }

  function byteLength(value) {
    return new TextEncoder().encode(value).length;
  }

  function formatKB(bytes) {
    const kb = bytes / 1024;
    return `${kb >= 10 ? kb.toFixed(0) : kb.toFixed(1)} KB`;
  }

  function updateStats() {
    const characterCount = Array.from(activeNote().text).length;
    const bytes = byteLength(JSON.stringify(documentState));
    ui.stats.textContent = `${characterCount} 字 · ${formatKB(bytes)} / 100 KB`;

    let warning = "";
    if (bytes > STORAGE_LIMIT_BYTES) warning = "已超过 100 KB 上限，请删减内容。";
    else if (bytes >= STORAGE_WARNING_BYTES) warning = "接近 100 KB 上限，建议删减内容。";
    ui.capacity.textContent = warning;
    ui.capacity.hidden = !warning;
  }

  function insertChecklistItem() {
    if (!loaded || loadFailed) return;
    const editor = ui.editor;
    const start = editor.selectionStart;
    const end = editor.selectionEnd;
    const prefix = start > 0 && editor.value[start - 1] !== "\n" ? "\n- [ ] " : "- [ ] ";
    const selected = editor.value.slice(start, end);
    const next = editor.value.slice(0, start) + prefix + selected + editor.value.slice(end);
    const caret = start + prefix.length + selected.length;
    setEditorValue(next, caret);
    editor.focus();
  }

  function toggleChecklistLine() {
    if (!loaded || loadFailed) return;
    const editor = ui.editor;
    const caret = editor.selectionStart;
    const lineStart = caret === 0 ? 0 : editor.value.lastIndexOf("\n", caret - 1) + 1;
    const nextNewline = editor.value.indexOf("\n", caret);
    const lineEnd = nextNewline === -1 ? editor.value.length : nextNewline;
    const line = editor.value.slice(lineStart, lineEnd);
    const match = line.match(/^(\s*- \[)([ xX])(\].*)$/);
    let nextLine;
    let nextCaret = caret;

    if (match) {
      nextLine = `${match[1]}${match[2].toLowerCase() === "x" ? " " : "x"}${match[3]}`;
    } else {
      nextLine = `- [ ] ${line}`;
      nextCaret += 6;
    }

    const next = editor.value.slice(0, lineStart) + nextLine + editor.value.slice(lineEnd);
    setEditorValue(next, nextCaret);
    editor.focus();
  }

  function setEditorValue(value, caret) {
    activeNote().text = value;
    ui.editor.value = value;
    ui.editor.setSelectionRange(caret, caret);
    markDirty();
  }

  function addNote() {
    if (!loaded || loadFailed) return;
    let index = documentState.notes.length + 1;
    const names = new Set(documentState.notes.map((note) => note.name));
    while (names.has(`便签 ${index}`)) index += 1;
    const note = createNote(`便签 ${index}`);
    documentState.notes.push(note);
    documentState.activeId = note.id;
    renderAll();
    markDirty();
    ui.editor.focus();
  }

  function deleteActiveNote() {
    if (!loaded || loadFailed) return;
    if (documentState.notes.length === 1) {
      documentState = createDefaultDocument();
    } else {
      const index = documentState.notes.findIndex((note) => note.id === documentState.activeId);
      documentState.notes.splice(index, 1);
      const next = documentState.notes[Math.min(index, documentState.notes.length - 1)];
      documentState.activeId = next.id;
    }
    renderAll();
    markDirty();
    ui.editor.focus();
  }

  function switchNote(id) {
    if (!loaded || loadFailed || id === documentState.activeId) return;
    if (!documentState.notes.some((note) => note.id === id)) return;
    documentState.activeId = id;
    renderAll();
    markDirty();
    ui.editor.focus();
  }

  function showRename() {
    if (!loaded || loadFailed) return;
    ui.renameRow.hidden = false;
    ui.renameInput.value = activeNote().name;
    ui.renameInput.setAttribute("aria-invalid", "false");
    ui.renameInput.focus();
    ui.renameInput.select();
  }

  function cancelRename() {
    ui.renameRow.hidden = true;
    ui.renameInput.setAttribute("aria-invalid", "false");
  }

  function commitRename() {
    if (ui.renameRow.hidden) return;
    const name = ui.renameInput.value.trim();
    if (!name) {
      ui.renameInput.setAttribute("aria-invalid", "true");
      ui.renameInput.focus();
      return;
    }
    activeNote().name = name.slice(0, 80);
    cancelRename();
    renderTabs();
    markDirty();
    ui.editor.focus();
  }

  function setControlsDisabled(disabled) {
    for (const control of [ui.add, ui.rename, ui.remove, ui.insertTask, ui.toggleTask, ui.editor]) {
      control.disabled = disabled;
    }
  }

  function renderAll() {
    cancelRename();
    renderTabs();
    ui.editor.value = activeNote().text;
    setControlsDisabled(!loaded || loadFailed);
    updateStats();
    updateSaveState();
  }

  function renderTabs() {
    const tabs = documentState.notes.map((note) => {
      const tab = button(note.name, `切换到${note.name}`);
      tab.className = `tab${note.id === documentState.activeId ? " active" : ""}`;
      tab.setAttribute("role", "tab");
      tab.setAttribute("aria-selected", note.id === documentState.activeId ? "true" : "false");
      tab.dataset.noteId = note.id;
      tab.disabled = !loaded || loadFailed;
      tab.addEventListener("click", () => switchNote(note.id));
      tab.addEventListener("dblclick", showRename);
      return tab;
    });
    ui.tabs.replaceChildren(...tabs);
  }

  function button(text, label) {
    const element = document.createElement("button");
    element.type = "button";
    element.className = "button";
    element.textContent = text;
    element.setAttribute("aria-label", label ?? text);
    return element;
  }

  function buildUI() {
    const root = document.getElementById("root");
    if (!root) throw new Error("Sticky Note root element is unavailable");

    const app = document.createElement("main");
    app.className = "app";
    app.setAttribute("aria-label", "便签");

    const tabBar = document.createElement("div");
    tabBar.className = "tab-bar";
    ui.tabs = document.createElement("div");
    ui.tabs.id = "tabs";
    ui.tabs.className = "tabs";
    ui.tabs.setAttribute("role", "tablist");
    ui.tabs.setAttribute("aria-label", "便签列表");
    ui.add = button("+", "新建便签");
    ui.add.id = "add-note";
    ui.add.className = "button icon-button";
    ui.add.title = "新建便签";
    tabBar.append(ui.tabs, ui.add);

    const actions = document.createElement("div");
    actions.className = "actions";
    ui.insertTask = button("插入清单", "在当前位置插入清单项");
    ui.insertTask.id = "insert-task";
    ui.toggleTask = button("切换勾选", "切换当前行勾选（Cmd/Ctrl+Enter）");
    ui.toggleTask.id = "toggle-task";
    ui.toggleTask.title = "切换当前行勾选（Cmd/Ctrl+Enter）";
    ui.rename = button("重命名", "重命名当前便签");
    ui.rename.id = "rename-note";
    ui.remove = button("删除", "删除当前便签");
    ui.remove.id = "delete-note";
    ui.remove.className = "button danger";
    actions.append(ui.insertTask, ui.toggleTask, ui.rename, ui.remove);

    ui.renameRow = document.createElement("div");
    ui.renameRow.id = "rename-row";
    ui.renameRow.className = "rename-row";
    ui.renameRow.hidden = true;
    ui.renameInput = document.createElement("input");
    ui.renameInput.id = "rename-input";
    ui.renameInput.maxLength = 80;
    ui.renameInput.setAttribute("aria-label", "便签名称");
    ui.renameInput.placeholder = "输入便签名称...";
    const saveName = button("保存", "保存便签名称");
    saveName.id = "save-name";
    const cancelName = button("取消", "取消重命名");
    cancelName.id = "cancel-rename";
    ui.renameRow.append(ui.renameInput, saveName, cancelName);
    ui.saveName = saveName;
    ui.cancelName = cancelName;

    ui.editor = document.createElement("textarea");
    ui.editor.id = "editor";
    ui.editor.placeholder = "写点什么...";
    ui.editor.setAttribute("aria-label", "便签内容");
    ui.editor.spellcheck = false;

    const statusBar = document.createElement("footer");
    statusBar.className = "status-bar";
    const saveGroup = document.createElement("div");
    saveGroup.className = "save-group";
    ui.saveStatus = document.createElement("span");
    ui.saveStatus.id = "save-status";
    ui.saveStatus.setAttribute("role", "status");
    ui.retry = button("重试", "重试存储操作");
    ui.retry.id = "retry-save";
    ui.retry.hidden = true;
    ui.saveDetail = document.createElement("span");
    ui.saveDetail.id = "save-detail";
    ui.saveDetail.className = "save-detail";
    saveGroup.append(ui.saveStatus, ui.retry, ui.saveDetail);

    const meta = document.createElement("div");
    meta.className = "meta";
    ui.capacity = document.createElement("div");
    ui.capacity.id = "capacity-warning";
    ui.capacity.className = "capacity";
    ui.capacity.hidden = true;
    ui.stats = document.createElement("div");
    ui.stats.id = "stats";
    ui.stats.className = "stats";
    meta.append(ui.capacity, ui.stats);
    statusBar.append(saveGroup, meta);

    app.append(tabBar, actions, ui.renameRow, ui.editor, statusBar);
    root.replaceChildren(app);
  }

  function bindEvents() {
    ui.add.addEventListener("click", addNote);
    ui.remove.addEventListener("click", deleteActiveNote);
    ui.rename.addEventListener("click", showRename);
    ui.saveName.addEventListener("click", commitRename);
    ui.cancelName.addEventListener("click", cancelRename);
    ui.insertTask.addEventListener("click", insertChecklistItem);
    ui.toggleTask.addEventListener("click", toggleChecklistLine);
    ui.retry.addEventListener("click", () => {
      if (loadFailed) void loadDocument();
      else void flushSave();
    });

    ui.renameInput.addEventListener("input", () => ui.renameInput.setAttribute("aria-invalid", "false"));
    ui.renameInput.addEventListener("keydown", (event) => {
      if (event.key === "Enter") {
        event.preventDefault();
        commitRename();
      } else if (event.key === "Escape") {
        event.preventDefault();
        cancelRename();
        ui.editor.focus();
      }
    });

    ui.editor.addEventListener("input", () => {
      activeNote().text = ui.editor.value;
      markDirty();
    });
    ui.editor.addEventListener("keydown", (event) => {
      if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
        event.preventDefault();
        toggleChecklistLine();
      }
    });
    ui.editor.addEventListener("blur", () => void flushSave());
    globalThis.addEventListener("blur", () => void flushSave());
    globalThis.addEventListener("pagehide", () => void flushSave());
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "hidden") void flushSave();
    });
  }

  function installStyles() {
    const style = document.createElement("style");
    style.textContent = `
html, body, #root { height: 100%; }
[hidden] { display: none !important; }
* { box-sizing: border-box; }
body {
  margin: 0;
  overflow: hidden;
  background: var(--background, #ffffff);
  color: var(--foreground, #171717);
  color-scheme: var(--color-scheme, light);
  font: 13px/1.5 -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
}
button, input, textarea { font: inherit; }
.app { height: 100%; min-height: 0; display: flex; flex-direction: column; background: var(--surface, var(--background)); }
.tab-bar { display: flex; align-items: center; gap: 6px; padding: 8px 8px 0; }
.tabs { min-width: 0; flex: 1; display: flex; gap: 4px; overflow-x: auto; scrollbar-width: thin; }
.tab {
  flex: 0 0 auto;
  max-width: 150px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  border: 1px solid transparent;
  border-radius: var(--radius, 6px);
  padding: 5px 9px;
  background: transparent;
  color: var(--muted-foreground, #666666);
  cursor: pointer;
}
.tab:hover { background: var(--surface-hover, #f3f3f3); color: var(--foreground); }
.tab.active { background: var(--surface-selected, #e8e8e8); color: var(--foreground); border-color: var(--border, #dddddd); }
.tab.active:hover { background: var(--surface-selected, #e8e8e8); }
.button {
  border: 1px solid var(--border, #dddddd);
  border-radius: var(--radius, 6px);
  padding: 4px 8px;
  background: var(--background, #ffffff);
  color: var(--foreground, #171717);
  cursor: pointer;
  white-space: nowrap;
}
.button:hover { background: var(--surface-hover, #f3f3f3); }
.button:disabled, .tab:disabled { opacity: .5; cursor: not-allowed; }
.button:focus-visible, .tab:focus-visible, input:focus-visible, textarea:focus-visible {
  outline: 2px solid var(--brand, #5965db);
  outline-offset: 1px;
}
.icon-button { flex: 0 0 auto; min-width: 30px; font-size: 18px; line-height: 1.2; padding: 3px 7px; }
.danger { color: var(--destructive, #b42318); }
.actions { display: flex; flex-wrap: wrap; gap: 5px; padding: 8px; }
.rename-row { display: flex; gap: 5px; padding: 0 8px 8px; }
.rename-row input {
  min-width: 0;
  flex: 1;
  border: 1px solid var(--border, #dddddd);
  border-radius: var(--radius, 6px);
  padding: 4px 7px;
  background: var(--background);
  color: var(--foreground);
}
.rename-row input[aria-invalid="true"] { border-color: var(--destructive, #b42318); }
#editor {
  min-height: 0;
  flex: 1;
  width: 100%;
  resize: none;
  border: 0;
  border-top: 1px solid var(--border, #dddddd);
  border-bottom: 1px solid var(--border, #dddddd);
  border-radius: 0;
  padding: 12px;
  background: var(--background, #ffffff);
  color: var(--foreground, #171717);
  outline: none;
  line-height: 1.65;
  tab-size: 2;
}
#editor:focus { box-shadow: inset 0 0 0 1px var(--brand, #5965db); }
#editor::placeholder { color: var(--muted-foreground, #777777); }
.status-bar { flex: 0 0 auto; padding: 7px 9px; background: var(--muted, var(--surface)); }
.save-group { min-width: 0; display: flex; align-items: center; gap: 6px; min-height: 24px; }
#save-status { flex: 0 0 auto; font-weight: 500; }
#retry-save { padding: 2px 7px; }
.save-detail { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--destructive, #b42318); }
.meta { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; color: var(--muted-foreground, #777777); font-size: 11px; }
.capacity { color: var(--destructive, #b42318); }
.stats { margin-left: auto; white-space: nowrap; }
`;
    document.head.appendChild(style);
  }
})();

export type ExtractedPinTargetKind = "selection" | "code" | "table";

export interface ExtractedPinTarget {
  kind: ExtractedPinTargetKind;
  /** Markdown snippet ready for PinnedItem.content. */
  content: string;
  /** Raw plain text (useful for "Copy selected text" or raw code copy). */
  plainText: string;
  /** Deterministic deduplication key scoped by the parent message/comment. */
  dedupeKey: string;
  /** Code language when kind === "code" or when a selection lies inside a fenced code block. */
  language?: string;
}

export interface ExtractPinTargetOptions {
  /** Enclosing message or comment element. */
  container: Element | null;
  /** The DOM element that received the contextmenu event. */
  target: Element | null;
  /** Stable prefix for this message/comment, e.g. `chat-msg:${id}` or `issue-comment:${id}`. */
  sourceKey: string;
  /** Optional explicit Selection instance (defaults to `window.getSelection()`). */
  selection?: Selection | null;
  /** Optional pre-captured selected text (for Desktop NativeContextMenu selectionActions). */
  selectedText?: string;
}

const DEFER_CONTEXT_MENU_SELECTOR =
  "a[href], img, video, input, textarea, [contenteditable='true'], [data-context-menu-content]";

/**
 * Deterministic 32-bit FNV-1a hash encoded in base36 for compact dedupe keys.
 */
export function hashPinContent(text: string): string {
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i++) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193);
  }
  return (hash >>> 0).toString(36);
}

/**
 * Returns true when a right-click target owns its own context menu (links,
 * images, videos, editable inputs, or attachments/mentions marked with
 * `data-context-menu-content`) and should NOT be intercepted by message-level
 * pin context menus.
 */
export function shouldDeferPinContextMenu(target: Element | null): boolean {
  if (!target) return false;
  return Boolean(target.closest(DEFER_CONTEXT_MENU_SELECTOR));
}

/**
 * Extracts a code language token from a `<pre>` / `<code>` element rendered by
 * RichContent (`language-ts`, `data-language="python"`, etc.).
 */
export function detectCodeLanguage(pre: Element): string | undefined {
  const codeEl = pre.querySelector("code");
  const candidates = [
    codeEl?.getAttribute("data-language"),
    pre.getAttribute("data-language"),
    codeEl?.className,
    pre.className,
  ];
  for (const candidate of candidates) {
    if (!candidate || typeof candidate !== "string") continue;
    const trimmed = candidate.trim();
    if (!trimmed) continue;
    if (!trimmed.includes(" ") && !trimmed.startsWith("language-") && !trimmed.startsWith("hljs")) {
      // Attribute value like data-language="python"
      return trimmed;
    }
    const match = /\blanguage-([a-zA-Z0-9_+#.-]+)/.exec(trimmed);
    if (match?.[1]) return match[1];
  }
  return undefined;
}

/**
 * Wraps code in a Markdown fenced code block, automatically choosing a fence
 * longer than any backtick run present inside the code itself.
 */
export function wrapCodeFence(code: string, language?: string): string {
  const body = code.replace(/\r\n/g, "\n").replace(/\n$/, "");
  const runs = body.match(/`+/g);
  const longest = runs ? Math.max(...runs.map((r) => r.length)) : 0;
  const fence = "`".repeat(Math.max(3, longest + 1));
  const lang = language ? language.trim() : "";
  return `${fence}${lang}\n${body}\n${fence}`;
}

function formatTableCell(cell: HTMLTableCellElement): string {
  return (cell.textContent ?? "")
    .trim()
    .replace(/\s+/g, " ")
    .replace(/\|/g, "\\|");
}

/**
 * Converts a rendered HTML `<table>` into a GFM Markdown table.
 */
export function extractTableMarkdown(table: HTMLTableElement): string {
  const rows = Array.from(table.rows, (row) =>
    Array.from(row.cells, formatTableCell),
  ).filter((cells) => cells.length > 0);

  if (rows.length === 0) return "";
  const width = Math.max(...rows.map((row) => row.length));
  if (width === 0) return "";

  const formatRow = (cells: string[]) =>
    `| ${Array.from({ length: width }, (_, index) => cells[index] ?? "").join(" | ")} |`;

  const [header, ...body] = rows;
  const separator = formatRow(Array<string>(width).fill("---"));
  return [formatRow(header!), separator, ...body.map(formatRow)].join("\n");
}

function elementFromNode(node: Node | null): Element | null {
  if (!node) return null;
  if (node instanceof Element) return node;
  return node.parentElement;
}

function rangeIntersectsNode(range: Range, node: Node): boolean {
  if (typeof range.intersectsNode === "function") {
    try {
      return range.intersectsNode(node);
    } catch {
      // Fallback below if detached or unsupported.
    }
  }
  return node.contains(range.commonAncestorContainer);
}

function findSelectionInsideContainer(
  container: Element | null,
  target: Element | null,
  selection: Selection | null,
): { text: string; insideCodePre: Element | null } | null {
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) {
    return null;
  }

  let intersectsContainer = container === null;
  let intersectsTarget = target === null;
  let commonPre: Element | null | undefined;

  for (let i = 0; i < selection.rangeCount; i++) {
    const range = selection.getRangeAt(i);
    if (container && rangeIntersectsNode(range, container)) {
      intersectsContainer = true;
    }
    if (target && rangeIntersectsNode(range, target)) {
      intersectsTarget = true;
    }
    const ancestorEl = elementFromNode(range.commonAncestorContainer);
    const rangePre = ancestorEl?.closest("pre") ?? null;
    const scopedPre =
      rangePre && (!container || container.contains(rangePre)) ? rangePre : null;
    if (commonPre === undefined) {
      commonPre = scopedPre;
    } else if (commonPre !== scopedPre) {
      commonPre = null;
    }
  }

  if (!intersectsContainer || !intersectsTarget) return null;

  const rawText = selection.toString();
  if (!rawText.trim()) return null;

  return {
    text: rawText,
    insideCodePre: commonPre ?? null,
  };
}

/**
 * Builds an ExtractedPinTarget from explicitly captured selection text (used by
 * Desktop NativeContextMenu `selectionActions` and shared with DOM extraction).
 */
export function buildSelectionPinTarget(
  sourceKey: string,
  selectedText: string,
  target?: Element | null,
  container?: Element | null,
): ExtractedPinTarget | null {
  const trimmed = selectedText.trim();
  if (!trimmed) return null;

  const pre = target?.closest("pre") ?? null;
  const scopedPre = pre && (!container || container.contains(pre)) ? pre : null;
  const language = scopedPre ? detectCodeLanguage(scopedPre) : undefined;
  const content = scopedPre
    ? wrapCodeFence(selectedText, language)
    : trimmed;

  return {
    kind: "selection",
    content,
    plainText: trimmed,
    dedupeKey: `${sourceKey}:selection:${hashPinContent(content)}`,
    language,
  };
}

/**
 * Extracts a targeted pin payload from a right-click inside a message or
 * comment:
 * 1. Active non-empty text selection intersecting the click target (preserves
 *    fenced code language when the selection is inside a `<pre>` block);
 * 2. `<pre>` code block under the cursor;
 * 3. `<table>` under the cursor;
 * 4. Otherwise `null` (caller falls back to pinning the whole message/comment).
 */
export function extractPinTarget(
  options: ExtractPinTargetOptions,
): ExtractedPinTarget | null {
  const { container, target, sourceKey, selectedText } = options;

  // 1. Explicit pre-captured selection text (e.g. Desktop selectionActions).
  if (typeof selectedText === "string" && selectedText.trim().length > 0) {
    return buildSelectionPinTarget(sourceKey, selectedText, target, container);
  }

  // 1b. Live DOM text selection inside the container.
  const selection =
    options.selection !== undefined
      ? options.selection
      : typeof window !== "undefined"
        ? window.getSelection()
        : null;
  const activeSelection = findSelectionInsideContainer(
    container,
    target,
    selection,
  );
  if (activeSelection) {
    const language = activeSelection.insideCodePre
      ? detectCodeLanguage(activeSelection.insideCodePre)
      : undefined;
    const content = activeSelection.insideCodePre
      ? wrapCodeFence(activeSelection.text, language)
      : activeSelection.text.trim();
    return {
      kind: "selection",
      content,
      plainText: activeSelection.text.trim(),
      dedupeKey: `${sourceKey}:selection:${hashPinContent(content)}`,
      language,
    };
  }

  if (!target) return null;

  // 2. Right-click inside a <pre> code block.
  const pre = target.closest("pre");
  if (pre && (!container || container.contains(pre))) {
    const codeNode = pre.querySelector("code") ?? pre;
    const rawCode = codeNode.textContent ?? "";
    if (rawCode.trim().length > 0) {
      const language = detectCodeLanguage(pre);
      const content = wrapCodeFence(rawCode, language);
      return {
        kind: "code",
        content,
        plainText: rawCode.replace(/\r\n/g, "\n").replace(/\n$/, ""),
        dedupeKey: `${sourceKey}:code:${hashPinContent(content)}`,
        language,
      };
    }
  }

  // 3. Right-click inside a <table>.
  const table = target.closest("table");
  if (table instanceof HTMLTableElement && (!container || container.contains(table))) {
    const markdown = extractTableMarkdown(table);
    if (markdown.length > 0) {
      return {
        kind: "table",
        content: markdown,
        plainText: markdown,
        dedupeKey: `${sourceKey}:table:${hashPinContent(markdown)}`,
      };
    }
  }

  return null;
}

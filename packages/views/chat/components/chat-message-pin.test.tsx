import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import { TooltipProvider } from "@multica/ui/components/ui/tooltip";
import { usePinnedPanelStore } from "@multica/core/pinned-panel";
import type { ChatMessage } from "@multica/core/types";
import type { ReactElement } from "react";
import enChat from "../../locales/en/chat.json";
import { findContextMenuScope } from "../../common/context-menu-scope";

const platform = vi.hoisted(() => ({ desktop: false }));
vi.mock("../../platform/local-directory", () => ({
  isDesktopShell: () => platform.desktop,
}));

vi.mock("react-virtuoso", () => ({
  Virtuoso: ({
    data,
    itemContent,
    computeItemKey,
  }: {
    data: unknown[];
    itemContent: (index: number, item: unknown) => ReactElement;
    computeItemKey: (index: number, item: unknown) => string;
  }) => (
    <div>
      {data.map((item, index) => (
        <div key={computeItemKey(index, item)}>{itemContent(index, item)}</div>
      ))}
    </div>
  ),
}));

import { ChatMessageList, type ChatMessagePinSource } from "./chat-message-list";

const TEST_RESOURCES = { en: { chat: enChat } };
const PIN_SOURCE: ChatMessagePinSource = {
  workspaceId: "ws-1",
  sessionTitle: "Right panel design",
  agentName: "Agent Ada",
  sourceRoute: "/acme/chat?session=session-1",
};

function message(content: string, role: ChatMessage["role"] = "assistant"): ChatMessage {
  return {
    id: "message-1",
    chat_session_id: "session-1",
    role,
    content,
    task_id: null,
    created_at: "2026-12-10T12:00:00Z",
    elapsed_ms: 1000,
  };
}

function renderList(content = "A settled answer", role: ChatMessage["role"] = "assistant") {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <TooltipProvider>
        <QueryClientProvider client={qc}>
          <ChatMessageList
            messages={[message(content, role)]}
            pendingTask={null}
            availability="online"
            pinSource={PIN_SOURCE}
          />
        </QueryClientProvider>
      </TooltipProvider>
    </I18nProvider>,
  );
}

function pinnedItems() {
  return usePinnedPanelStore.getState().byWorkspace["ws-1"]?.items ?? [];
}

function menuLabels(menu: HTMLElement) {
  return Array.from(menu.querySelectorAll('[role="menuitem"]'), (item) => item.textContent?.trim());
}

function selectText(element: HTMLElement, start: number, end: number) {
  const text = element.firstChild;
  if (!text) throw new Error("Expected a text node");
  const range = document.createRange();
  range.setStart(text, start);
  range.setEnd(text, end);
  const selection = window.getSelection()!;
  selection.removeAllRanges();
  selection.addRange(range);
}

beforeEach(() => {
  platform.desktop = false;
  usePinnedPanelStore.setState({
    byWorkspace: {},
    highlightedItemId: null,
    highlightSeq: 0,
  });
});

afterEach(() => {
  window.getSelection()?.removeAllRanges();
});

describe("ChatMessageList right-panel pinning", () => {
  it("pins a whole settled message with its source metadata from the row menu", async () => {
    renderList();

    fireEvent.contextMenu(screen.getByText("A settled answer"));
    const menu = await screen.findByRole("menu");
    expect(menuLabels(menu)).toEqual(["Pin to right", "Copy"]);

    fireEvent.click(screen.getByRole("menuitem", { name: "Pin to right" }));
    expect(pinnedItems()).toHaveLength(1);
    expect(pinnedItems()[0]).toMatchObject({
      dedupeKey: "chat-msg:message-1:whole",
      sourceKind: "chat-message",
      content: "A settled answer",
      authorName: "Agent Ada",
      sourceLabel: "Right panel design",
      sourceRoute: "/acme/chat?session=session-1",
    });
  });

  it("pins the whole reply from the quiet footer button", () => {
    renderList();

    fireEvent.click(screen.getByRole("button", { name: "Pin to right" }));

    expect(pinnedItems()).toHaveLength(1);
    expect(pinnedItems()[0]).toMatchObject({
      sourceKind: "chat-message",
      content: "A settled answer",
    });
  });

  it("puts copy, selection pinning, and whole-message pinning first for selected text", async () => {
    renderList("Hello selected world", "user");
    const text = screen.getByText("Hello selected world");
    selectText(text, 6, 14);

    fireEvent.contextMenu(text);
    const menu = await screen.findByRole("menu");
    expect(menuLabels(menu)).toEqual([
      "Copy selected text",
      "Pin selection to right",
      "Pin entire message to right",
      "Copy",
    ]);

    fireEvent.click(screen.getByRole("menuitem", { name: "Pin selection to right" }));
    expect(pinnedItems()[0]).toMatchObject({
      sourceKind: "selection",
      content: "selected",
      sourceLabel: "Right panel design",
    });
  });

  it("pins a fenced code block from its rendered pre element", async () => {
    renderList("```ts\nconst answer = 42;\n```");
    const code = await screen.findByText("const");

    fireEvent.contextMenu(code);
    const menu = await screen.findByRole("menu");
    expect(menuLabels(menu)?.slice(0, 2)).toEqual([
      "Pin code block to right",
      "Pin entire message to right",
    ]);

    fireEvent.click(screen.getByRole("menuitem", { name: "Pin code block to right" }));
    expect(pinnedItems()[0]).toMatchObject({
      sourceKind: "block",
      blockKind: "code",
      content: "```ts\nconst answer = 42;\n```",
    });
  });

  it("pins a rendered table as Markdown", async () => {
    renderList("| Name | Value |\n| --- | --- |\n| Answer | 42 |");
    const cell = await screen.findByText("Answer");

    fireEvent.contextMenu(cell);
    const menu = await screen.findByRole("menu");
    expect(menuLabels(menu)?.slice(0, 2)).toEqual([
      "Pin table to right",
      "Pin entire message to right",
    ]);

    fireEvent.click(screen.getByRole("menuitem", { name: "Pin table to right" }));
    expect(pinnedItems()[0]).toMatchObject({
      sourceKind: "block",
      blockKind: "table",
      content: "| Name | Value |\n| --- | --- |\n| Answer | 42 |",
    });
  });

  it("does not intercept link, image, or attachment context menus", () => {
    const { container } = renderList();
    const row = container.querySelector('[data-mc="chat-message"]')!;
    const link = document.createElement("a");
    link.href = "https://example.com";
    link.textContent = "external";
    const image = document.createElement("img");
    image.alt = "diagram";
    const attachment = document.createElement("div");
    attachment.setAttribute("data-context-menu-content", "");
    attachment.textContent = "attachment";
    row.append(link, image, attachment);

    for (const target of [link, image, attachment]) {
      expect(fireEvent.contextMenu(target)).toBe(true);
      expect(screen.queryByRole("menu")).toBeNull();
    }
  });

  it("exposes selection and code-block actions to the desktop native menu", async () => {
    platform.desktop = true;
    renderList("```ts\nconst answer = 42;\n```");
    const code = await screen.findByText("const");

    expect(fireEvent.contextMenu(code)).toBe(true);
    expect(screen.queryByRole("menu")).toBeNull();
    const codeScope = findContextMenuScope(code);
    expect(codeScope.contentActions.map((action) => action.label)).toEqual([
      "Pin code block to right",
    ]);
    codeScope.contentActions[0]!.onSelect();
    expect(pinnedItems()[0]).toMatchObject({ blockKind: "code" });

    const selectionScope = findContextMenuScope(code);
    const selectionAction = selectionScope.selectionActions("answer")[0]!;
    expect(selectionAction.label).toBe("Pin selection to right");
    selectionAction.onSelect();
    expect(pinnedItems()[0]).toMatchObject({
      sourceKind: "selection",
      content: "answer",
    });
  });
});

import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import {
  PINNED_PANEL_MAX_WIDTH,
  PINNED_PANEL_MIN_WIDTH,
  usePinnedPanelStore,
} from "@multica/core/pinned-panel";
import enCommon from "../locales/en/common.json";
import enEditor from "../locales/en/editor.json";
import enLayout from "../locales/en/layout.json";

const mocks = vi.hoisted(() => ({
  isMobile: false,
  workspace: { id: "ws-1", name: "Acme", slug: "acme" } as {
    id: string;
    name: string;
    slug: string;
  } | null,
  push: vi.fn(),
  copyText: vi.fn(async () => true),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => mocks.workspace,
  useWorkspaceSlug: () => mocks.workspace?.slug ?? null,
}));

vi.mock("@multica/ui/hooks/use-mobile", () => ({
  useIsMobile: () => mocks.isMobile,
}));

vi.mock("@multica/ui/lib/clipboard", () => ({
  copyText: mocks.copyText,
}));

vi.mock("../navigation", () => ({
  useOptionalNavigation: () => ({
    pathname: "/acme/chat",
    push: mocks.push,
    replace: vi.fn(),
    back: vi.fn(),
    openPathInNewTab: vi.fn(),
  }),
  useAppOrigin: () => "https://app.example.test",
  resolveClickIntent: () => "same-tab",
}));

import { PinnedRightPanel } from "./pinned-right-panel";

const TEST_RESOURCES = {
  en: { common: enCommon, editor: enEditor, layout: enLayout },
};

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      {children}
    </I18nProvider>
  );
}

describe("PinnedRightPanel", () => {
  beforeEach(() => {
    window.localStorage.clear();
    usePinnedPanelStore.setState({
      byWorkspace: {},
      highlightedItemId: null,
      highlightSeq: 0,
    });
    mocks.isMobile = false;
    mocks.workspace = { id: "ws-1", name: "Acme", slug: "acme" };
    mocks.push.mockClear();
    mocks.copyText.mockClear();
  });

  it("renders nothing when the workspace has no pinned items", () => {
    const { container } = render(<PinnedRightPanel />, { wrapper: Wrapper });
    expect(container).toBeEmptyDOMElement();
  });

  it("renders pinned markdown via RichContent and supports copy, jump to source, collapse, and unpin", async () => {
    const first = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      authorName: "Tutu",
      sourceLabel: "Architecture chat",
      content: "**Key decision**: use side-by-side split pane.",
      sourceRoute: "/acme/chat?session=sess-1",
    })!;
    const second = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "issue-comment:2:code:abc",
      sourceKind: "block",
      blockKind: "code",
      authorName: "Shimamura",
      sourceLabel: "LVIY-418",
      content: "```ts\nconst pinned = true;\n```",
      sourceRoute: "/acme/issues/issue-1#comment-2",
    })!;

    render(<PinnedRightPanel />, { wrapper: Wrapper });

    const panel = screen.getByTestId("pinned-right-panel");
    expect(panel).toBeVisible();
    expect(screen.getByText("Key decision")).toBeVisible();
    expect(screen.getByText("Code")).toBeVisible();

    // Jump to source navigates to the card's sourceRoute.
    const jumpButtons = screen.getAllByRole("button", { name: "Go to source" });
    fireEvent.click(jumpButtons[0]!);
    expect(mocks.push).toHaveBeenCalledWith("/acme/issues/issue-1#comment-2");

    // Copy button copies markdown content.
    const copyButtons = screen.getAllByRole("button", { name: "Copy" });
    fireEvent.click(copyButtons[1]!);
    expect(mocks.copyText).toHaveBeenCalledWith(
      "**Key decision**: use side-by-side split pane.",
    );

    // Collapse toggles card body into a compact summary.
    const secondCard = screen.getByTestId(`pinned-panel-card-${second.item.id}`);
    expect(secondCard).toHaveAttribute("data-collapsed", "false");
    fireEvent.click(screen.getAllByRole("button", { name: "Collapse item" })[0]!);
    expect(secondCard).toHaveAttribute("data-collapsed", "true");

    // Unpinning one item keeps the remaining item open.
    fireEvent.click(screen.getAllByRole("button", { name: "Unpin" })[0]!);
    expect(screen.queryByTestId(`pinned-panel-card-${second.item.id}`)).not.toBeInTheDocument();
    expect(screen.getByTestId(`pinned-panel-card-${first.item.id}`)).toBeVisible();

    // Clearing all removes the panel completely (0px).
    fireEvent.click(screen.getByTestId("pinned-right-panel-clear"));
    expect(screen.queryByTestId("pinned-right-panel")).not.toBeInTheDocument();
    expect(screen.queryByTestId("pinned-right-panel-reopen")).not.toBeInTheDocument();
  });

  it("shows a compact right-edge reopen badge when collapsed and toggles via Cmd/Ctrl+Shift+.", () => {
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      content: "Keep watching this metric",
    });

    render(<PinnedRightPanel />, { wrapper: Wrapper });

    expect(screen.getByTestId("pinned-right-panel")).toBeVisible();

    // Collapse via header button -> compact badge appears with count.
    fireEvent.click(screen.getByTestId("pinned-right-panel-collapse"));
    expect(screen.queryByTestId("pinned-right-panel")).not.toBeInTheDocument();
    const reopen = screen.getByTestId("pinned-right-panel-reopen");
    expect(reopen).toBeVisible();
    expect(reopen).toHaveTextContent("1");

    // Click reopen -> panel opens again.
    fireEvent.click(reopen);
    expect(screen.getByTestId("pinned-right-panel")).toBeVisible();

    // Keyboard shortcut Cmd+Shift+. collapses and reopens.
    fireEvent.keyDown(document, { key: ">", code: "Period", metaKey: true, shiftKey: true });
    expect(screen.queryByTestId("pinned-right-panel")).not.toBeInTheDocument();
    expect(screen.getByTestId("pinned-right-panel-reopen")).toBeVisible();

    fireEvent.keyDown(document, { key: ".", code: "Period", ctrlKey: true, shiftKey: true });
    expect(screen.getByTestId("pinned-right-panel")).toBeVisible();
  });

  it("clamps width between 280px and 640px while dragging the left resize handle", () => {
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      content: "Resizable content",
    });
    usePinnedPanelStore.getState().setWidth("ws-1", 400);

    render(<PinnedRightPanel />, { wrapper: Wrapper });

    const panel = screen.getByTestId("pinned-right-panel");
    const handle = screen.getByTestId("pinned-right-panel-resize");
    expect(panel).toHaveStyle({ width: "400px" });

    // Drag left by 500px -> clamped to MAX_WIDTH (640px).
    fireEvent.pointerDown(handle, { button: 0, clientX: 600 });
    fireEvent.pointerMove(window, { clientX: 100 });
    expect(panel).toHaveStyle({ width: `${PINNED_PANEL_MAX_WIDTH}px` });

    // Drag right by 400px from start -> clamped to MIN_WIDTH (280px).
    fireEvent.pointerMove(window, { clientX: 1000 });
    expect(panel).toHaveStyle({ width: `${PINNED_PANEL_MIN_WIDTH}px` });

    fireEvent.pointerUp(window);
    expect(usePinnedPanelStore.getState().byWorkspace["ws-1"]?.width).toBe(
      PINNED_PANEL_MIN_WIDTH,
    );
  });

  it("degrades to a right-side Sheet drawer on narrow viewports", () => {
    mocks.isMobile = true;
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      content: "Drawer content",
    });

    render(<PinnedRightPanel />, { wrapper: Wrapper });

    expect(screen.queryByTestId("pinned-right-panel")).not.toBeInTheDocument();
    const drawer = screen.getByTestId("pinned-right-panel-drawer");
    expect(drawer).toBeVisible();
    expect(drawer).toHaveTextContent("Drawer content");
  });
});

// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  PINNED_PANEL_DEFAULT_WIDTH,
  PINNED_PANEL_MAX_WIDTH,
  PINNED_PANEL_MIN_WIDTH,
  PINNED_PANEL_STORAGE_KEY,
  clampPinnedPanelWidth,
  selectPinnedItems,
  selectPinnedPanelOpen,
  selectPinnedPanelWidth,
  usePinnedPanelStore,
} from "./store";

function resetStore() {
  window.localStorage.clear();
  usePinnedPanelStore.setState({
    byWorkspace: {},
    highlightedItemId: null,
    highlightSeq: 0,
  });
}

beforeEach(() => {
  resetStore();
});

describe("usePinnedPanelStore", () => {
  it("pins new items to the top, opens the panel, and sets highlight", () => {
    const store = usePinnedPanelStore.getState();
    const first = store.pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      authorName: "Tutu",
      sourceLabel: "Design review",
      content: "First message",
      sourceRoute: "/acme/chat?session=s1",
    });
    const second = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "issue-comment:2",
      sourceKind: "issue-comment",
      authorName: "Shimamura",
      sourceLabel: "LVIY-418",
      content: "Second message",
      sourceRoute: "/acme/issues/i1#comment-2",
    });

    expect(first?.deduplicated).toBe(false);
    expect(second?.deduplicated).toBe(false);

    const state = usePinnedPanelStore.getState();
    const items = selectPinnedItems("ws-1")(state);
    expect(items.map((i) => i.dedupeKey)).toEqual(["issue-comment:2", "chat-msg:1"]);
    expect(selectPinnedPanelOpen("ws-1")(state)).toBe(true);
    expect(state.highlightedItemId).toBe(second?.item.id);
    expect(state.highlightSeq).toBe(2);
  });

  it("ignores empty content when no attachments are provided", () => {
    const result = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "empty",
      sourceKind: "selection",
      content: "   \n\t ",
    });

    expect(result).toBeNull();
    expect(selectPinnedItems("ws-1")(usePinnedPanelStore.getState())).toEqual([]);
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(false);
  });

  it("deduplicates by dedupeKey, expands collapsed items, moves to top, opens panel, and bumps highlight", () => {
    const first = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      content: "Original text",
    });
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:2",
      sourceKind: "chat-message",
      content: "Another message",
    });
    usePinnedPanelStore.getState().setCollapsed("ws-1", first!.item.id, true);
    usePinnedPanelStore.getState().setOpen("ws-1", false);

    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(false);

    const dup = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "chat-msg:1",
      sourceKind: "chat-message",
      content: "Original text",
      sourceLabel: "Updated label",
    });

    expect(dup?.deduplicated).toBe(true);
    expect(dup?.item.id).toBe(first?.item.id);

    const state = usePinnedPanelStore.getState();
    const items = selectPinnedItems("ws-1")(state);
    expect(items).toHaveLength(2);
    expect(items[0]?.id).toBe(first?.item.id);
    expect(items[0]?.collapsed).toBe(false);
    expect(items[0]?.sourceLabel).toBe("Updated label");
    expect(selectPinnedPanelOpen("ws-1")(state)).toBe(true);
    expect(state.highlightedItemId).toBe(first?.item.id);
    expect(state.highlightSeq).toBe(3);
  });

  it("isolates items, open state, and width across workspaces", () => {
    const { pinItem, setWidth, setOpen } = usePinnedPanelStore.getState();
    pinItem("ws-a", {
      dedupeKey: "k1",
      sourceKind: "chat-message",
      content: "Workspace A item",
    });
    pinItem("ws-b", {
      dedupeKey: "k2",
      sourceKind: "issue-comment",
      content: "Workspace B item",
    });
    setWidth("ws-a", 460);
    setWidth("ws-b", 320);
    setOpen("ws-a", false);

    const state = usePinnedPanelStore.getState();
    expect(selectPinnedItems("ws-a")(state).map((i) => i.content)).toEqual(["Workspace A item"]);
    expect(selectPinnedItems("ws-b")(state).map((i) => i.content)).toEqual(["Workspace B item"]);
    expect(selectPinnedPanelOpen("ws-a")(state)).toBe(false);
    expect(selectPinnedPanelOpen("ws-b")(state)).toBe(true);
    expect(selectPinnedPanelWidth("ws-a")(state)).toBe(460);
    expect(selectPinnedPanelWidth("ws-b")(state)).toBe(320);
  });

  it("toggles per-item collapse and removes items, auto-closing when last item is unpinned", () => {
    const first = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "k1",
      sourceKind: "chat-message",
      content: "One",
    })!;
    const second = usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "k2",
      sourceKind: "chat-message",
      content: "Two",
    })!;
    usePinnedPanelStore.getState().setWidth("ws-1", 500);

    usePinnedPanelStore.getState().toggleCollapsed("ws-1", first.item.id);
    expect(
      selectPinnedItems("ws-1")(usePinnedPanelStore.getState()).find((i) => i.id === first.item.id)
        ?.collapsed,
    ).toBe(true);

    usePinnedPanelStore.getState().unpinItem("ws-1", second.item.id);
    expect(selectPinnedItems("ws-1")(usePinnedPanelStore.getState())).toHaveLength(1);
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(true);

    usePinnedPanelStore.getState().unpinItem("ws-1", first.item.id);
    const state = usePinnedPanelStore.getState();
    expect(selectPinnedItems("ws-1")(state)).toEqual([]);
    expect(selectPinnedPanelOpen("ws-1")(state)).toBe(false);
    expect(selectPinnedPanelWidth("ws-1")(state)).toBe(500);
  });

  it("clears workspace items and auto-closes panel while preserving width", () => {
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "k1",
      sourceKind: "chat-message",
      content: "One",
    });
    usePinnedPanelStore.getState().setWidth("ws-1", 420);
    usePinnedPanelStore.getState().clearWorkspace("ws-1");

    const state = usePinnedPanelStore.getState();
    expect(selectPinnedItems("ws-1")(state)).toEqual([]);
    expect(selectPinnedPanelOpen("ws-1")(state)).toBe(false);
    expect(selectPinnedPanelWidth("ws-1")(state)).toBe(420);
  });

  it("refuses to open when empty and toggles open/closed when items exist", () => {
    usePinnedPanelStore.getState().setOpen("ws-1", true);
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(false);

    usePinnedPanelStore.getState().toggleOpen("ws-1");
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(false);

    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "k1",
      sourceKind: "chat-message",
      content: "Content",
    });
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(true);

    usePinnedPanelStore.getState().toggleOpen("ws-1");
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(false);

    usePinnedPanelStore.getState().toggleOpen("ws-1");
    expect(selectPinnedPanelOpen("ws-1")(usePinnedPanelStore.getState())).toBe(true);
  });

  it("clamps panel width between 280px and 640px", () => {
    expect(clampPinnedPanelWidth(100)).toBe(PINNED_PANEL_MIN_WIDTH);
    expect(clampPinnedPanelWidth(900)).toBe(PINNED_PANEL_MAX_WIDTH);
    expect(clampPinnedPanelWidth(Number.NaN)).toBe(PINNED_PANEL_DEFAULT_WIDTH);
    expect(clampPinnedPanelWidth(412.6)).toBe(413);

    usePinnedPanelStore.getState().setWidth("ws-1", 120);
    expect(selectPinnedPanelWidth("ws-1")(usePinnedPanelStore.getState())).toBe(
      PINNED_PANEL_MIN_WIDTH,
    );

    usePinnedPanelStore.getState().setWidth("ws-1", 999);
    expect(selectPinnedPanelWidth("ws-1")(usePinnedPanelStore.getState())).toBe(
      PINNED_PANEL_MAX_WIDTH,
    );
  });

  it("persists to localStorage and falls back safely on corrupted JSON or storage errors", async () => {
    usePinnedPanelStore.getState().pinItem("ws-1", {
      dedupeKey: "persist-key",
      sourceKind: "block",
      blockKind: "code",
      content: "```ts\nconst x = 1;\n```",
    });
    usePinnedPanelStore.getState().setWidth("ws-1", 440);

    const raw = window.localStorage.getItem(PINNED_PANEL_STORAGE_KEY);
    expect(raw).toBeTruthy();
    const parsed = JSON.parse(raw!);
    expect(parsed.state.byWorkspace["ws-1"].width).toBe(440);
    expect(parsed.state.byWorkspace["ws-1"].items).toHaveLength(1);
    expect(parsed.state.highlightedItemId).toBeUndefined();

    // Corrupted JSON falls back cleanly on rehydration.
    window.localStorage.setItem(PINNED_PANEL_STORAGE_KEY, "{not-valid-json");
    usePinnedPanelStore.setState({ byWorkspace: {} });
    await usePinnedPanelStore.persist.rehydrate();
    expect(usePinnedPanelStore.getState().byWorkspace).toEqual({});

    // Out-of-bounds width and malformed entries are sanitized on rehydration.
    window.localStorage.setItem(
      PINNED_PANEL_STORAGE_KEY,
      JSON.stringify({
        state: {
          byWorkspace: {
            "ws-1": {
              items: [
                { bad: true },
                {
                  id: "p1",
                  dedupeKey: "k1",
                  sourceKind: "chat-message",
                  content: "Valid",
                  collapsed: false,
                  pinnedAt: 100,
                },
              ],
              isOpen: true,
              width: 9999,
            },
          },
        },
        version: 1,
      }),
    );
    await usePinnedPanelStore.persist.rehydrate();
    const hydrated = usePinnedPanelStore.getState();
    expect(selectPinnedItems("ws-1")(hydrated)).toHaveLength(1);
    expect(selectPinnedPanelWidth("ws-1")(hydrated)).toBe(PINNED_PANEL_MAX_WIDTH);

    // Storage write errors do not throw out of store mutations.
    const setItemSpy = vi
      .spyOn(Storage.prototype, "setItem")
      .mockImplementation(() => {
        throw new Error("QuotaExceededError");
      });
    expect(() =>
      usePinnedPanelStore.getState().pinItem("ws-1", {
        dedupeKey: "k2",
        sourceKind: "chat-message",
        content: "Still works in memory",
      }),
    ).not.toThrow();
    setItemSpy.mockRestore();
  });

  it("returns stable empty array references for missing workspaces", () => {
    const state = usePinnedPanelStore.getState();
    const a = selectPinnedItems(null)(state);
    const b = selectPinnedItems("unknown")(state);
    expect(a).toBe(b);
    expect(a).toEqual([]);
  });
});

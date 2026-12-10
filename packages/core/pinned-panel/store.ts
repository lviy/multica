"use client";

import { create } from "zustand";
import { createJSONStorage, persist, type StateStorage } from "zustand/middleware";
import { defaultStorage } from "../platform/storage";
import type { Attachment } from "../types";

export const PINNED_PANEL_STORAGE_KEY = "multica:pinned-right-panel:v1";
export const PINNED_PANEL_MIN_WIDTH = 280;
export const PINNED_PANEL_MAX_WIDTH = 640;
export const PINNED_PANEL_DEFAULT_WIDTH = 380;
export const MAX_PINNED_ITEMS_PER_WORKSPACE = 50;
const MAX_WORKSPACES = 50;

export type PinnedSourceKind =
  | "chat-message"
  | "issue-comment"
  | "selection"
  | "block";

export type PinnedBlockKind = "code" | "table";

export interface PinnedItem {
  id: string;
  dedupeKey: string;
  sourceKind: PinnedSourceKind;
  blockKind?: PinnedBlockKind;
  authorName?: string;
  sourceLabel?: string;
  content: string;
  attachments?: Attachment[];
  sourceRoute?: string;
  collapsed: boolean;
  pinnedAt: number;
}

export interface PinItemInput {
  dedupeKey: string;
  sourceKind: PinnedSourceKind;
  blockKind?: PinnedBlockKind;
  authorName?: string;
  sourceLabel?: string;
  content: string;
  attachments?: Attachment[];
  sourceRoute?: string;
}

export interface PinItemResult {
  item: PinnedItem;
  deduplicated: boolean;
}

export interface WorkspacePinnedPanelState {
  items: PinnedItem[];
  isOpen: boolean;
  width: number;
}

interface PersistedPinnedPanelState {
  byWorkspace: Record<string, WorkspacePinnedPanelState>;
}

interface PinnedPanelState extends PersistedPinnedPanelState {
  highlightedItemId: string | null;
  highlightSeq: number;
  pinItem: (wsId: string, input: PinItemInput) => PinItemResult | null;
  unpinItem: (wsId: string, itemId: string) => void;
  clearWorkspace: (wsId: string) => void;
  toggleCollapsed: (wsId: string, itemId: string) => void;
  setCollapsed: (wsId: string, itemId: string, collapsed: boolean) => void;
  setOpen: (wsId: string, open: boolean) => void;
  toggleOpen: (wsId: string) => void;
  setWidth: (wsId: string, width: number) => void;
  clearHighlight: () => void;
  pruneWorkspaces: (activeWsIds: string[]) => void;
}

const EMPTY_ITEMS: PinnedItem[] = [];

const DEFAULT_WORKSPACE_STATE: WorkspacePinnedPanelState = {
  items: EMPTY_ITEMS,
  isOpen: false,
  width: PINNED_PANEL_DEFAULT_WIDTH,
};

let idCounter = 0;

function generatePinnedItemId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  idCounter += 1;
  return `pin-${Date.now()}-${idCounter}`;
}

export function clampPinnedPanelWidth(width: number): number {
  if (!Number.isFinite(width)) return PINNED_PANEL_DEFAULT_WIDTH;
  return Math.round(
    Math.min(Math.max(width, PINNED_PANEL_MIN_WIDTH), PINNED_PANEL_MAX_WIDTH),
  );
}

const VALID_SOURCE_KINDS = new Set<PinnedSourceKind>([
  "chat-message",
  "issue-comment",
  "selection",
  "block",
]);

function sanitizePinnedItem(raw: unknown): PinnedItem | null {
  if (!raw || typeof raw !== "object") return null;
  const candidate = raw as Partial<PinnedItem>;
  if (
    typeof candidate.id !== "string" ||
    candidate.id.length === 0 ||
    typeof candidate.dedupeKey !== "string" ||
    candidate.dedupeKey.length === 0 ||
    typeof candidate.content !== "string" ||
    !candidate.sourceKind ||
    !VALID_SOURCE_KINDS.has(candidate.sourceKind)
  ) {
    return null;
  }
  return {
    id: candidate.id,
    dedupeKey: candidate.dedupeKey,
    sourceKind: candidate.sourceKind,
    blockKind:
      candidate.blockKind === "code" || candidate.blockKind === "table"
        ? candidate.blockKind
        : undefined,
    authorName: typeof candidate.authorName === "string" ? candidate.authorName : undefined,
    sourceLabel: typeof candidate.sourceLabel === "string" ? candidate.sourceLabel : undefined,
    content: candidate.content,
    attachments: Array.isArray(candidate.attachments) ? candidate.attachments : undefined,
    sourceRoute: typeof candidate.sourceRoute === "string" ? candidate.sourceRoute : undefined,
    collapsed: typeof candidate.collapsed === "boolean" ? candidate.collapsed : false,
    pinnedAt: typeof candidate.pinnedAt === "number" && Number.isFinite(candidate.pinnedAt)
      ? candidate.pinnedAt
      : 0,
  };
}

function sanitizeWorkspaceState(raw: unknown): WorkspacePinnedPanelState | null {
  if (!raw || typeof raw !== "object") return null;
  const candidate = raw as Partial<WorkspacePinnedPanelState>;
  const items = Array.isArray(candidate.items)
    ? candidate.items
        .map(sanitizePinnedItem)
        .filter((item): item is PinnedItem => item !== null)
        .slice(0, MAX_PINNED_ITEMS_PER_WORKSPACE)
    : [];
  const width =
    typeof candidate.width === "number"
      ? clampPinnedPanelWidth(candidate.width)
      : PINNED_PANEL_DEFAULT_WIDTH;
  const isOpen = items.length > 0 && Boolean(candidate.isOpen);
  return { items, isOpen, width };
}

function sanitizeByWorkspace(raw: unknown): Record<string, WorkspacePinnedPanelState> {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  const result: Record<string, WorkspacePinnedPanelState> = {};
  for (const [wsId, value] of Object.entries(raw as Record<string, unknown>)) {
    if (!wsId) continue;
    const sanitized = sanitizeWorkspaceState(value);
    if (sanitized) result[wsId] = sanitized;
  }
  return result;
}

const safeStorage: StateStorage = {
  getItem: (name) => {
    try {
      return defaultStorage.getItem(name);
    } catch {
      return null;
    }
  },
  setItem: (name, value) => {
    try {
      defaultStorage.setItem(name, value);
    } catch {
      // Storage quota exceeded or privacy mode — keep in-memory state working.
    }
  },
  removeItem: (name) => {
    try {
      defaultStorage.removeItem(name);
    } catch {
      // Ignore storage errors on removal.
    }
  },
};

function capWorkspaces(
  byWorkspace: Record<string, WorkspacePinnedPanelState>,
): Record<string, WorkspacePinnedPanelState> {
  const ids = Object.keys(byWorkspace);
  if (ids.length <= MAX_WORKSPACES) return byWorkspace;
  const oldest = ids.reduce((oldestId, candidateId) => {
    const a = byWorkspace[oldestId]?.items[0]?.pinnedAt ?? 0;
    const b = byWorkspace[candidateId]?.items[0]?.pinnedAt ?? 0;
    return b < a ? candidateId : oldestId;
  });
  const { [oldest]: _, ...rest } = byWorkspace;
  return rest;
}

export const usePinnedPanelStore = create<PinnedPanelState>()(
  persist(
    (set, get) => ({
      byWorkspace: {},
      highlightedItemId: null,
      highlightSeq: 0,

      pinItem: (wsId, input) => {
        if (!wsId) return null;
        const hasAttachments = Boolean(input.attachments && input.attachments.length > 0);
        if (!input.content.trim() && !hasAttachments) return null;

        const now = Date.now();
        const currentBucket = get().byWorkspace[wsId] ?? DEFAULT_WORKSPACE_STATE;
        const existingIndex = currentBucket.items.findIndex(
          (item) => item.dedupeKey === input.dedupeKey,
        );

        if (existingIndex >= 0) {
          const existing = currentBucket.items[existingIndex]!;
          const updated: PinnedItem = {
            ...existing,
            sourceKind: input.sourceKind,
            blockKind: input.blockKind ?? existing.blockKind,
            authorName: input.authorName ?? existing.authorName,
            sourceLabel: input.sourceLabel ?? existing.sourceLabel,
            content: input.content,
            attachments: input.attachments ?? existing.attachments,
            sourceRoute: input.sourceRoute ?? existing.sourceRoute,
            collapsed: false,
            pinnedAt: now,
          };
          const remaining = currentBucket.items.filter((_, idx) => idx !== existingIndex);
          const nextBucket: WorkspacePinnedPanelState = {
            ...currentBucket,
            items: [updated, ...remaining],
            isOpen: true,
          };
          set((state) => ({
            byWorkspace: { ...state.byWorkspace, [wsId]: nextBucket },
            highlightedItemId: updated.id,
            highlightSeq: state.highlightSeq + 1,
          }));
          return { item: updated, deduplicated: true };
        }

        const created: PinnedItem = {
          id: generatePinnedItemId(),
          dedupeKey: input.dedupeKey,
          sourceKind: input.sourceKind,
          blockKind: input.blockKind,
          authorName: input.authorName,
          sourceLabel: input.sourceLabel,
          content: input.content,
          attachments: input.attachments,
          sourceRoute: input.sourceRoute,
          collapsed: false,
          pinnedAt: now,
        };

        const nextItems = [created, ...currentBucket.items].slice(
          0,
          MAX_PINNED_ITEMS_PER_WORKSPACE,
        );
        const nextBucket: WorkspacePinnedPanelState = {
          items: nextItems,
          isOpen: true,
          width: currentBucket.width,
        };

        set((state) => ({
          byWorkspace: capWorkspaces({ ...state.byWorkspace, [wsId]: nextBucket }),
          highlightedItemId: created.id,
          highlightSeq: state.highlightSeq + 1,
        }));
        return { item: created, deduplicated: false };
      },

      unpinItem: (wsId, itemId) =>
        set((state) => {
          const bucket = state.byWorkspace[wsId];
          if (!bucket) return state;
          const nextItems = bucket.items.filter((item) => item.id !== itemId);
          if (nextItems.length === bucket.items.length) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: {
                ...bucket,
                items: nextItems,
                isOpen: nextItems.length === 0 ? false : bucket.isOpen,
              },
            },
            highlightedItemId:
              state.highlightedItemId === itemId ? null : state.highlightedItemId,
          };
        }),

      clearWorkspace: (wsId) =>
        set((state) => {
          const bucket = state.byWorkspace[wsId];
          if (!bucket || (bucket.items.length === 0 && !bucket.isOpen)) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: {
                ...bucket,
                items: EMPTY_ITEMS,
                isOpen: false,
              },
            },
            highlightedItemId: null,
          };
        }),

      toggleCollapsed: (wsId, itemId) =>
        set((state) => {
          const bucket = state.byWorkspace[wsId];
          if (!bucket) return state;
          let changed = false;
          const nextItems = bucket.items.map((item) => {
            if (item.id !== itemId) return item;
            changed = true;
            return { ...item, collapsed: !item.collapsed };
          });
          if (!changed) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: { ...bucket, items: nextItems },
            },
          };
        }),

      setCollapsed: (wsId, itemId, collapsed) =>
        set((state) => {
          const bucket = state.byWorkspace[wsId];
          if (!bucket) return state;
          let changed = false;
          const nextItems = bucket.items.map((item) => {
            if (item.id !== itemId || item.collapsed === collapsed) return item;
            changed = true;
            return { ...item, collapsed };
          });
          if (!changed) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: { ...bucket, items: nextItems },
            },
          };
        }),

      setOpen: (wsId, open) =>
        set((state) => {
          if (!wsId) return state;
          const bucket = state.byWorkspace[wsId] ?? DEFAULT_WORKSPACE_STATE;
          const nextOpen = bucket.items.length > 0 ? open : false;
          if (bucket.isOpen === nextOpen && state.byWorkspace[wsId]) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: { ...bucket, isOpen: nextOpen },
            },
          };
        }),

      toggleOpen: (wsId) =>
        set((state) => {
          if (!wsId) return state;
          const bucket = state.byWorkspace[wsId];
          if (!bucket || bucket.items.length === 0) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: { ...bucket, isOpen: !bucket.isOpen },
            },
          };
        }),

      setWidth: (wsId, width) =>
        set((state) => {
          if (!wsId) return state;
          const bucket = state.byWorkspace[wsId] ?? DEFAULT_WORKSPACE_STATE;
          const clamped = clampPinnedPanelWidth(width);
          if (bucket.width === clamped && state.byWorkspace[wsId]) return state;
          return {
            byWorkspace: {
              ...state.byWorkspace,
              [wsId]: { ...bucket, width: clamped },
            },
          };
        }),

      clearHighlight: () =>
        set((state) =>
          state.highlightedItemId === null ? state : { highlightedItemId: null },
        ),

      pruneWorkspaces: (activeWsIds) =>
        set((state) => {
          const allow = new Set(activeWsIds);
          let changed = false;
          const next: Record<string, WorkspacePinnedPanelState> = {};
          for (const [wsId, bucket] of Object.entries(state.byWorkspace)) {
            if (allow.has(wsId)) next[wsId] = bucket;
            else changed = true;
          }
          return changed ? { byWorkspace: next } : state;
        }),
    }),
    {
      name: PINNED_PANEL_STORAGE_KEY,
      storage: createJSONStorage(() => safeStorage),
      partialize: (state): PersistedPinnedPanelState => ({
        byWorkspace: state.byWorkspace,
      }),
      version: 1,
      merge: (persistedState, currentState) => {
        const persisted = persistedState as Partial<PersistedPinnedPanelState> | null | undefined;
        return {
          ...currentState,
          byWorkspace: sanitizeByWorkspace(persisted?.byWorkspace),
        };
      },
      migrate: () => ({ byWorkspace: {} }),
    },
  ),
);

export function selectPinnedItems(wsId: string | null | undefined) {
  return (state: PinnedPanelState): PinnedItem[] =>
    wsId ? (state.byWorkspace[wsId]?.items ?? EMPTY_ITEMS) : EMPTY_ITEMS;
}

export function selectPinnedPanelOpen(wsId: string | null | undefined) {
  return (state: PinnedPanelState): boolean => {
    if (!wsId) return false;
    const bucket = state.byWorkspace[wsId];
    return Boolean(bucket && bucket.items.length > 0 && bucket.isOpen);
  };
}

export function selectPinnedPanelWidth(wsId: string | null | undefined) {
  return (state: PinnedPanelState): number =>
    wsId
      ? (state.byWorkspace[wsId]?.width ?? PINNED_PANEL_DEFAULT_WIDTH)
      : PINNED_PANEL_DEFAULT_WIDTH;
}

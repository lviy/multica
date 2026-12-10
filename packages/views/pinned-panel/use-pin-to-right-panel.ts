"use client";

import { useCallback } from "react";
import {
  usePinnedPanelStore,
  type PinItemResult,
  type PinnedSourceKind,
} from "@multica/core/pinned-panel";
import type { Attachment } from "@multica/core/types";
import {
  buildSelectionPinTarget,
  type ExtractedPinTarget,
} from "./extract-pin-target";

export interface RightPanelPinSource {
  workspaceId: string;
  /** Stable identity of the containing chat message or issue comment. */
  sourceKey: string;
  sourceKind: Extract<PinnedSourceKind, "chat-message" | "issue-comment">;
  content: string;
  attachments?: Attachment[];
  authorName?: string;
  sourceLabel?: string;
  sourceRoute?: string;
}

function currentSelectionElement(): Element | null {
  if (typeof window === "undefined") return null;
  const selection = window.getSelection();
  if (!selection || selection.rangeCount === 0) return null;
  const node = selection.getRangeAt(0).commonAncestorContainer;
  return node instanceof Element ? node : node.parentElement;
}

/** Shared write path for whole messages/comments and extracted pin targets. */
export function usePinToRightPanel(source: RightPanelPinSource | null) {
  const pinItem = usePinnedPanelStore((state) => state.pinItem);
  const workspaceId = source?.workspaceId;
  const sourceKey = source?.sourceKey;
  const sourceKind = source?.sourceKind;
  const content = source?.content;
  const attachments = source?.attachments;
  const authorName = source?.authorName;
  const sourceLabel = source?.sourceLabel;
  const sourceRoute = source?.sourceRoute;

  const pinWhole = useCallback((): PinItemResult | null => {
    if (!workspaceId || !sourceKey || !sourceKind || content === undefined) return null;
    return pinItem(workspaceId, {
      dedupeKey: `${sourceKey}:whole`,
      sourceKind,
      content,
      attachments,
      authorName,
      sourceLabel,
      sourceRoute,
    });
  }, [
    attachments,
    authorName,
    content,
    pinItem,
    sourceKey,
    sourceKind,
    sourceLabel,
    sourceRoute,
    workspaceId,
  ]);

  const pinTarget = useCallback((target: ExtractedPinTarget): PinItemResult | null => {
    if (!workspaceId || !sourceKey || !sourceKind) return null;
    return pinItem(workspaceId, {
      dedupeKey: target.dedupeKey,
      sourceKind: target.kind === "selection" ? "selection" : "block",
      blockKind: target.kind === "selection" ? undefined : target.kind,
      content: target.content,
      authorName,
      sourceLabel,
      sourceRoute,
    });
  }, [authorName, pinItem, sourceKey, sourceKind, sourceLabel, sourceRoute, workspaceId]);

  const pinSelection = useCallback((selectedText: string): PinItemResult | null => {
    if (!sourceKey) return null;
    const target = buildSelectionPinTarget(
      sourceKey,
      selectedText,
      currentSelectionElement(),
    );
    return target ? pinTarget(target) : null;
  }, [pinTarget, sourceKey]);

  return {
    enabled: Boolean(workspaceId && sourceKey && sourceKind),
    pinWhole,
    pinTarget,
    pinSelection,
  };
}

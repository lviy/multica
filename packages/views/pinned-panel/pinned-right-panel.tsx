"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { PanelRightClose, Pin, Trash2 } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Sheet, SheetContent } from "@multica/ui/components/ui/sheet";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import { useIsMobile } from "@multica/ui/hooks/use-mobile";
import { cn } from "@multica/ui/lib/utils";
import { useCurrentWorkspace } from "@multica/core/paths";
import {
  PINNED_PANEL_MAX_WIDTH,
  PINNED_PANEL_MIN_WIDTH,
  clampPinnedPanelWidth,
  selectPinnedItems,
  selectPinnedPanelOpen,
  selectPinnedPanelWidth,
  usePinnedPanelStore,
} from "@multica/core/pinned-panel";
import { isImeComposing } from "@multica/core/utils";
import { useT } from "../i18n";
import { RichContentScrollRootProvider } from "../rich-content/scroll-root";
import { PinnedPanelCard } from "./pinned-panel-card";

const HIGHLIGHT_DURATION_MS = 1800;
const KEYBOARD_RESIZE_STEP_PX = 16;

function getToggleShortcutHint(): string {
  if (
    typeof navigator !== "undefined" &&
    /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent)
  ) {
    return "⇧⌘.";
  }
  return "Ctrl+Shift+.";
}

function isToggleShortcutEvent(event: KeyboardEvent): boolean {
  if (!(event.metaKey || event.ctrlKey) || !event.shiftKey || event.altKey) {
    return false;
  }
  return event.code === "Period" || event.key === "." || event.key === ">";
}

/**
 * Side-by-side right pinned reference panel mounted at the far right of Web's
 * `AppShellCard` and Desktop's `MainCanvas`.
 *
 * - Completely unmounted (0px) when the current workspace has no pinned items.
 * - On desktop wide screens, renders as a resizable flex sibling so chat
 *   messages, composer, FloatingChat, and PluginSidebarDock shift left without
 *   overlap.
 * - On narrow viewports (`< 768px`), degrades to a right-side Sheet drawer.
 * - When collapsed while items remain, renders a compact edge badge to reopen.
 */
export function PinnedRightPanel() {
  const { t } = useT("layout");
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const isMobile = useIsMobile();

  const items = usePinnedPanelStore(selectPinnedItems(wsId));
  const isOpen = usePinnedPanelStore(selectPinnedPanelOpen(wsId));
  const width = usePinnedPanelStore(selectPinnedPanelWidth(wsId));
  const highlightedItemId = usePinnedPanelStore((s) => s.highlightedItemId);
  const highlightSeq = usePinnedPanelStore((s) => s.highlightSeq);
  const unpinItem = usePinnedPanelStore((s) => s.unpinItem);
  const clearWorkspace = usePinnedPanelStore((s) => s.clearWorkspace);
  const toggleCollapsed = usePinnedPanelStore((s) => s.toggleCollapsed);
  const setOpen = usePinnedPanelStore((s) => s.setOpen);
  const toggleOpen = usePinnedPanelStore((s) => s.toggleOpen);
  const setWidth = usePinnedPanelStore((s) => s.setWidth);
  const clearHighlight = usePinnedPanelStore((s) => s.clearHighlight);

  const [isResizing, setIsResizing] = useState(false);
  const [scrollRoot, setScrollRoot] = useState<HTMLDivElement | null>(null);
  const widthRef = useRef(width);
  widthRef.current = width;

  // Global Cmd+Shift+. / Ctrl+Shift+. toggle when the workspace has pinned items.
  useEffect(() => {
    if (!wsId || items.length === 0) return;

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.repeat || isImeComposing(event)) return;
      if (!isToggleShortcutEvent(event)) return;
      event.preventDefault();
      toggleOpen(wsId);
    };

    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, [items.length, toggleOpen, wsId]);

  // Auto-fade duplicate/new pin highlight.
  useEffect(() => {
    if (!highlightedItemId) return;
    const timer = window.setTimeout(() => {
      clearHighlight();
    }, HIGHLIGHT_DURATION_MS);
    return () => window.clearTimeout(timer);
  }, [clearHighlight, highlightedItemId, highlightSeq]);

  const startResize = useCallback(
    (event: React.PointerEvent<HTMLDivElement>) => {
      if (event.button !== 0 || !wsId) return;
      event.preventDefault();
      event.stopPropagation();

      const startX = event.clientX;
      const startWidth = widthRef.current;
      setIsResizing(true);
      const prevUserSelect = document.body.style.userSelect;
      const prevCursor = document.body.style.cursor;
      document.body.style.userSelect = "none";
      document.body.style.cursor = "col-resize";

      const handleMove = (moveEvent: PointerEvent) => {
        const deltaX = moveEvent.clientX - startX;
        const nextWidth = clampPinnedPanelWidth(startWidth - deltaX);
        setWidth(wsId, nextWidth);
      };

      const handleEnd = () => {
        window.removeEventListener("pointermove", handleMove);
        window.removeEventListener("pointerup", handleEnd);
        window.removeEventListener("pointercancel", handleEnd);
        document.body.style.userSelect = prevUserSelect;
        document.body.style.cursor = prevCursor;
        setIsResizing(false);
      };

      window.addEventListener("pointermove", handleMove);
      window.addEventListener("pointerup", handleEnd);
      window.addEventListener("pointercancel", handleEnd);
    },
    [setWidth, wsId],
  );

  const handleResizeKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLDivElement>) => {
      if (!wsId) return;
      if (event.key === "ArrowLeft") {
        event.preventDefault();
        setWidth(wsId, clampPinnedPanelWidth(widthRef.current + KEYBOARD_RESIZE_STEP_PX));
      } else if (event.key === "ArrowRight") {
        event.preventDefault();
        setWidth(wsId, clampPinnedPanelWidth(widthRef.current - KEYBOARD_RESIZE_STEP_PX));
      }
    },
    [setWidth, wsId],
  );

  if (!wsId || items.length === 0) {
    return null;
  }

  const shortcutHint = getToggleShortcutHint();
  const countLabel = t(($) => $.pinned_panel.count, { count: items.length });

  // Collapsed state with remaining items: show compact right-edge reopen badge.
  if (!isOpen) {
    return (
      <Tooltip>
        <TooltipTrigger
          render={
            <button
              type="button"
              data-slot="pinned-right-panel-reopen"
              data-testid="pinned-right-panel-reopen"
              aria-expanded={false}
              aria-label={`${t(($) => $.pinned_panel.open_panel)} (${countLabel})`}
              onClick={() => setOpen(wsId, true)}
              className="absolute top-16 right-0 z-30 flex cursor-pointer items-center gap-1 rounded-l-lg border border-r-0 border-surface-border bg-surface-raised/95 px-2 py-1.5 text-caption font-medium text-muted-foreground shadow-[var(--floating-shadow)] backdrop-blur-sm transition-colors hover:bg-surface-hover hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/70"
            />
          }
        >
          <Pin className="size-3.5 shrink-0" />
          <span className="tabular-nums">{items.length}</span>
        </TooltipTrigger>
        <TooltipContent side="left">
          <span>{t(($) => $.pinned_panel.open_panel)}</span>
          <span className="ml-1.5 opacity-70">{shortcutHint}</span>
        </TooltipContent>
      </Tooltip>
    );
  }

  const panelInner = (
    <div className="flex h-full min-h-0 flex-col bg-page-canvas">
      {/* Header */}
      <header className="flex h-11 shrink-0 items-center justify-between gap-2 border-b border-border px-3">
        <div className="flex min-w-0 items-center gap-1.5">
          <Pin className="size-3.5 shrink-0 text-muted-foreground" />
          <h2 className="truncate text-label font-medium text-foreground">
            {t(($) => $.pinned_panel.title)}
          </h2>
          <span className="inline-flex h-4 min-w-4 items-center justify-center rounded-full bg-muted px-1.5 text-[11px] font-medium tabular-nums text-muted-foreground">
            {items.length}
          </span>
        </div>

        <div className="flex shrink-0 items-center gap-0.5">
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  data-testid="pinned-right-panel-clear"
                  className="text-muted-foreground hover:text-destructive"
                  aria-label={t(($) => $.pinned_panel.clear_all)}
                  onClick={() => clearWorkspace(wsId)}
                />
              }
            >
              <Trash2 className="size-3.5" />
            </TooltipTrigger>
            <TooltipContent side="bottom">
              {t(($) => $.pinned_panel.clear_all)}
            </TooltipContent>
          </Tooltip>

          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  data-testid="pinned-right-panel-collapse"
                  className="text-muted-foreground"
                  aria-label={t(($) => $.pinned_panel.collapse_panel)}
                  onClick={() => setOpen(wsId, false)}
                />
              }
            >
              <PanelRightClose className="size-3.5" />
            </TooltipTrigger>
            <TooltipContent side="bottom">
              <span>{t(($) => $.pinned_panel.collapse_panel)}</span>
              <span className="ml-1.5 opacity-70">{shortcutHint}</span>
            </TooltipContent>
          </Tooltip>
        </div>
      </header>

      {/* Scrollable pinned cards */}
      <div
        ref={setScrollRoot}
        data-slot="pinned-right-panel-body"
        className="min-h-0 flex-1 overflow-y-auto p-2.5"
      >
        <RichContentScrollRootProvider scrollRoot={scrollRoot}>
          <div className={cn("flex flex-col gap-2.5", items.length === 1 && "h-full")}>
            {items.map((item) => (
              <PinnedPanelCard
                key={item.id}
                item={item}
                singleItem={items.length === 1}
                isHighlighted={highlightedItemId === item.id}
                highlightSeq={highlightSeq}
                onToggleCollapse={() => toggleCollapsed(wsId, item.id)}
                onUnpin={() => unpinItem(wsId, item.id)}
              />
            ))}
          </div>
        </RichContentScrollRootProvider>
      </div>
    </div>
  );

  // Narrow viewport fallback: right drawer Sheet so main content isn't squished.
  if (isMobile) {
    return (
      <Sheet open onOpenChange={(next) => setOpen(wsId, next)}>
        <SheetContent
          side="right"
          showCloseButton={false}
          data-testid="pinned-right-panel-drawer"
          aria-label={t(($) => $.pinned_panel.title)}
          className="w-[min(92vw,420px)] max-w-none gap-0 p-0"
        >
          {panelInner}
        </SheetContent>
      </Sheet>
    );
  }

  // Desktop wide screen: true side-by-side split pane on the far right.
  return (
    <aside
      data-slot="pinned-right-panel"
      data-testid="pinned-right-panel"
      aria-label={t(($) => $.pinned_panel.title)}
      style={{ width }}
      className="relative flex h-full shrink-0 flex-col border-l border-border bg-page-canvas"
    >
      {/* Left-edge drag resize handle */}
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label={t(($) => $.pinned_panel.resize)}
        aria-valuemin={PINNED_PANEL_MIN_WIDTH}
        aria-valuemax={PINNED_PANEL_MAX_WIDTH}
        aria-valuenow={width}
        tabIndex={0}
        data-testid="pinned-right-panel-resize"
        onPointerDown={startResize}
        onKeyDown={handleResizeKeyDown}
        className={cn(
          "group absolute inset-y-0 -left-1 z-20 w-2 cursor-col-resize focus-visible:outline-none",
          isResizing && "bg-brand/20",
        )}
      >
        <div
          className={cn(
            "mx-auto h-full w-px transition-colors group-hover:w-0.5 group-hover:bg-brand/50 group-focus-visible:w-0.5 group-focus-visible:bg-brand",
            isResizing ? "w-0.5 bg-brand" : "bg-transparent",
          )}
        />
      </div>

      {panelInner}
    </aside>
  );
}

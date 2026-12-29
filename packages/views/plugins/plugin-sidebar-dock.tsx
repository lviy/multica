"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { GripVertical, PanelLeft, PanelRight, Pin, PinOff, Plug, X } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import { cn } from "@multica/ui/lib/utils";
import { useFeatureEnabled } from "@multica/core/config";
import { PLUGINS_V1_FLAG } from "@multica/core/feature-flags";
import { useCurrentWorkspace } from "@multica/core/paths";
import { useIsGuest } from "@multica/core/permissions";
import { pluginInstallationsOptions } from "@multica/core/plugins";
import type { PluginInstallation, PluginSurface } from "@multica/core/types";
import { isImeComposing } from "@multica/core/utils";
import { useT } from "../i18n";
import { isDesktopShell } from "../platform/local-directory";
import { PluginSurfaceFrame } from "./plugin-surface-frame";

export const SIDEBAR_DOCK_STORAGE_KEY = "multica:plugin-sidebar-dock:v1";

export type SidebarDockSide = "left" | "right";

export interface PluginSidebarTarget {
  installation: PluginInstallation;
  surface: PluginSurface;
}

export interface SidebarDockState {
  side: SidebarDockSide;
  open: boolean;
  pinned: boolean;
  topPercent: number;
  width: number;
  height: number;
  activeKey: string | null;
}

const MIN_WIDTH = 260;
const MAX_WIDTH = 560;
const DEFAULT_WIDTH = 340;
const MIN_HEIGHT = 240;
const MAX_HEIGHT = 760;
const DEFAULT_HEIGHT = 440;
const MIN_TOP_PERCENT = 12;
const MAX_TOP_PERCENT = 80;
const DEFAULT_TOP_PERCENT = 42;
const DRAG_THRESHOLD_PX = 5;
// Reserves room for the top header strip and the bottom-right ChatFab / ChatBar edge.
const TOP_CLEARANCE_PX = 12;
const BOTTOM_CLEARANCE_PX = 84;

const DEFAULT_DOCK_STATE: SidebarDockState = {
  side: "right",
  open: false,
  pinned: false,
  topPercent: DEFAULT_TOP_PERCENT,
  width: DEFAULT_WIDTH,
  height: DEFAULT_HEIGHT,
  activeKey: null,
};

function clamp(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return min;
  if (max < min) return min;
  return Math.min(Math.max(value, min), max);
}

export function pluginSidebarPanelKey(target: PluginSidebarTarget): string {
  return `${target.installation.id}:${target.surface.key}`;
}

/**
 * Collects `sidebar_panel` surfaces from enabled installations for the current platform.
 *
 * Exported for unit tests: the filter is a product contract shared across web and desktop.
 */
export function collectSidebarPanelSurfaces(
  installations: readonly PluginInstallation[],
  platform: "web" | "desktop",
): PluginSidebarTarget[] {
  const targets: PluginSidebarTarget[] = [];
  for (const installation of installations) {
    // Explicit === true: a missing or non-boolean field must never silently mount plugin UI.
    if (installation.enabled !== true) continue;
    for (const surface of installation.surfaces ?? []) {
      if (surface.type !== "sidebar_panel") continue;
      const platforms = surface.platforms ?? [];
      if (platforms.length > 0 && !platforms.includes(platform)) continue;
      targets.push({ installation, surface });
    }
  }
  return targets;
}

function readPersistedDockState(): SidebarDockState {
  if (typeof window === "undefined") return DEFAULT_DOCK_STATE;
  try {
    const raw = window.localStorage.getItem(SIDEBAR_DOCK_STORAGE_KEY);
    if (!raw) return DEFAULT_DOCK_STATE;
    const parsed = JSON.parse(raw) as Partial<SidebarDockState> | null;
    if (!parsed || typeof parsed !== "object") return DEFAULT_DOCK_STATE;
    return {
      side: parsed.side === "left" || parsed.side === "right" ? parsed.side : DEFAULT_DOCK_STATE.side,
      open: typeof parsed.open === "boolean" ? parsed.open : DEFAULT_DOCK_STATE.open,
      pinned: typeof parsed.pinned === "boolean" ? parsed.pinned : DEFAULT_DOCK_STATE.pinned,
      topPercent:
        typeof parsed.topPercent === "number"
          ? clamp(parsed.topPercent, MIN_TOP_PERCENT, MAX_TOP_PERCENT)
          : DEFAULT_DOCK_STATE.topPercent,
      width:
        typeof parsed.width === "number"
          ? clamp(parsed.width, MIN_WIDTH, MAX_WIDTH)
          : DEFAULT_DOCK_STATE.width,
      height:
        typeof parsed.height === "number"
          ? clamp(parsed.height, MIN_HEIGHT, MAX_HEIGHT)
          : DEFAULT_DOCK_STATE.height,
      activeKey: typeof parsed.activeKey === "string" && parsed.activeKey.length > 0 ? parsed.activeKey : null,
    };
  } catch {
    return DEFAULT_DOCK_STATE;
  }
}

function writePersistedDockState(state: SidebarDockState): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(SIDEBAR_DOCK_STORAGE_KEY, JSON.stringify(state));
  } catch {
    // Storage quota or privacy mode — keep in-memory state working silently.
  }
}

function getShortcutHint(): string {
  if (typeof navigator !== "undefined" && /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent)) {
    return "⌘.";
  }
  return "Ctrl+.";
}

/**
 * Edge-docked mount point for `sidebar_panel` plugin surfaces.
 *
 * Docks a compact vertical handle flush against the left or right edge of the
 * workspace content canvas, expands into a resizable floating panel, and keeps
 * each opened surface iframe mounted while collapsed for instant zero-flicker
 * re-open.
 */
export function PluginSidebarDock() {
  const { t } = useT("issues");
  const pluginsEnabled = useFeatureEnabled(PLUGINS_V1_FLAG, false);
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const isPeer = workspace?.is_peer === true;
  const isGuest = useIsGuest(wsId || undefined);
  const platform = isDesktopShell() ? "desktop" : "web";

  const { data } = useQuery({
    ...pluginInstallationsOptions(wsId),
    enabled: pluginsEnabled && !isGuest && !isPeer && wsId.length > 0,
  });

  const surfaces = useMemo(
    () => (pluginsEnabled && !isGuest && !isPeer ? collectSidebarPanelSurfaces(data?.plugins ?? [], platform) : []),
    [data, isGuest, isPeer, platform, pluginsEnabled],
  );

  const [state, setState] = useState<SidebarDockState>(readPersistedDockState);
  const [mountedKeys, setMountedKeys] = useState<string[]>([]);
  const [isInteracting, setIsInteracting] = useState(false);
  const [containerSize, setContainerSize] = useState<{ width: number; height: number }>({
    width: 0,
    height: 0,
  });

  const anchorRef = useRef<HTMLDivElement>(null);
  const dockRef = useRef<HTMLDivElement>(null);
  const suppressTabClickRef = useRef(false);
  const stateRef = useRef(state);
  stateRef.current = state;

  const updateState = useCallback((updater: (prev: SidebarDockState) => SidebarDockState) => {
    setState((prev) => {
      const next = updater(prev);
      writePersistedDockState(next);
      return next;
    });
  }, []);

  // Resolve the active surface, falling back to the first available surface if
  // the previously selected one was disabled or uninstalled.
  const activeTarget = useMemo(() => {
    if (surfaces.length === 0) return null;
    if (state.activeKey) {
      const found = surfaces.find((target) => pluginSidebarPanelKey(target) === state.activeKey);
      if (found) return found;
    }
    return surfaces[0] ?? null;
  }, [surfaces, state.activeKey]);

  const activeKey = activeTarget ? pluginSidebarPanelKey(activeTarget) : null;

  // Lazy mount on first open, and keep previously opened surfaces mounted while
  // collapsed so reopening is instantaneous. Drop keys that were uninstalled.
  useEffect(() => {
    const validKeys = new Set(surfaces.map(pluginSidebarPanelKey));
    setMountedKeys((prev) => {
      const filtered = prev.filter((key) => validKeys.has(key));
      if (state.open && activeKey && !filtered.includes(activeKey)) {
        return [...filtered, activeKey];
      }
      if (filtered.length === prev.length) return prev;
      return filtered;
    });
  }, [activeKey, state.open, surfaces]);

  // Track the parent content column dimensions so we keep the dock and panel
  // cleanly within bounds and clear of the bottom-right Chat launcher.
  useEffect(() => {
    const parent = anchorRef.current?.parentElement;
    if (!parent) return;

    const measure = () => {
      setContainerSize({
        width: parent.clientWidth,
        height: parent.clientHeight,
      });
    };
    measure();

    if (typeof ResizeObserver === "undefined") {
      window.addEventListener("resize", measure);
      return () => window.removeEventListener("resize", measure);
    }

    const observer = new ResizeObserver(measure);
    observer.observe(parent);
    return () => observer.disconnect();
  }, [isGuest, pluginsEnabled, surfaces.length]);

  // Unpinned panels collapse automatically when clicking outside the dock.
  useEffect(() => {
    if (!state.open || state.pinned || surfaces.length === 0) return;

    const handlePointerDown = (event: PointerEvent) => {
      if (dockRef.current && event.target instanceof Node && dockRef.current.contains(event.target)) {
        return;
      }
      updateState((prev) => (prev.open && !prev.pinned ? { ...prev, open: false } : prev));
    };

    document.addEventListener("pointerdown", handlePointerDown);
    return () => document.removeEventListener("pointerdown", handlePointerDown);
  }, [state.open, state.pinned, surfaces.length, updateState]);

  // Global keyboard toggle: Cmd+. / Ctrl+. toggles the dock; Escape collapses when unpinned.
  useEffect(() => {
    if (surfaces.length === 0) return;

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.repeat || isImeComposing(event)) return;
      if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key === ".") {
        event.preventDefault();
        updateState((prev) => ({ ...prev, open: !prev.open }));
        return;
      }
      if (event.key === "Escape" && stateRef.current.open && !stateRef.current.pinned) {
        event.preventDefault();
        updateState((prev) => ({ ...prev, open: false }));
      }
    };

    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, [surfaces.length, updateState]);

  const effectiveContainerWidth =
    containerSize.width > 0 ? containerSize.width : typeof window !== "undefined" ? window.innerWidth : 1200;
  const effectiveContainerHeight =
    containerSize.height > 0 ? containerSize.height : typeof window !== "undefined" ? window.innerHeight : 800;

  const startVerticalDrag = useCallback(
    (event: React.PointerEvent, opts: { allowClickToggle: boolean }) => {
      if (event.button !== 0) return;
      const startY = event.clientY;
      const startTopPercent = stateRef.current.topPercent;
      const heightBasis = Math.max(effectiveContainerHeight, 200);
      let dragged = false;

      const handleMove = (moveEvent: PointerEvent) => {
        const deltaY = moveEvent.clientY - startY;
        if (!dragged && Math.abs(deltaY) < DRAG_THRESHOLD_PX) return;
        if (!dragged) {
          dragged = true;
          setIsInteracting(true);
        }
        const nextPercent = clamp(startTopPercent + (deltaY / heightBasis) * 100, MIN_TOP_PERCENT, MAX_TOP_PERCENT);
        updateState((prev) => ({ ...prev, topPercent: Math.round(nextPercent * 10) / 10 }));
      };

      const handleUp = () => {
        window.removeEventListener("pointermove", handleMove);
        window.removeEventListener("pointerup", handleUp);
        window.removeEventListener("pointercancel", handleUp);
        if (dragged) {
          setIsInteracting(false);
          if (opts.allowClickToggle) {
            suppressTabClickRef.current = true;
          }
        }
      };

      window.addEventListener("pointermove", handleMove);
      window.addEventListener("pointerup", handleUp);
      window.addEventListener("pointercancel", handleUp);
    },
    [effectiveContainerHeight, updateState],
  );

  const startResize = useCallback(
    (event: React.PointerEvent, edges: { horizontal?: boolean; vertical?: boolean }) => {
      if (event.button !== 0) return;
      event.preventDefault();
      event.stopPropagation();

      const startX = event.clientX;
      const startY = event.clientY;
      const startWidth = stateRef.current.width;
      const startHeight = stateRef.current.height;
      const side = stateRef.current.side;
      const maxWidth = Math.min(MAX_WIDTH, Math.max(MIN_WIDTH, effectiveContainerWidth - 32));
      const maxHeight = Math.min(
        MAX_HEIGHT,
        Math.max(MIN_HEIGHT, effectiveContainerHeight - TOP_CLEARANCE_PX - BOTTOM_CLEARANCE_PX),
      );

      setIsInteracting(true);

      const handleMove = (moveEvent: PointerEvent) => {
        const deltaX = moveEvent.clientX - startX;
        const deltaY = moveEvent.clientY - startY;
        updateState((prev) => ({
          ...prev,
          width: edges.horizontal
            ? Math.round(clamp(side === "right" ? startWidth - deltaX : startWidth + deltaX, MIN_WIDTH, maxWidth))
            : prev.width,
          height: edges.vertical ? Math.round(clamp(startHeight + deltaY, MIN_HEIGHT, maxHeight)) : prev.height,
        }));
      };

      const handleUp = () => {
        window.removeEventListener("pointermove", handleMove);
        window.removeEventListener("pointerup", handleUp);
        window.removeEventListener("pointercancel", handleUp);
        setIsInteracting(false);
      };

      window.addEventListener("pointermove", handleMove);
      window.addEventListener("pointerup", handleUp);
      window.addEventListener("pointercancel", handleUp);
    },
    [effectiveContainerHeight, effectiveContainerWidth, updateState],
  );

  if (!pluginsEnabled || isGuest || surfaces.length === 0 || !activeTarget) {
    return null;
  }

  const panelWidth = Math.min(state.width, Math.max(MIN_WIDTH, effectiveContainerWidth - 24));
  const panelHeight = Math.min(
    state.height,
    Math.max(MIN_HEIGHT, effectiveContainerHeight - TOP_CLEARANCE_PX - BOTTOM_CLEARANCE_PX),
  );
  const anchorY = (state.topPercent / 100) * effectiveContainerHeight;
  const maxPanelTop = Math.max(TOP_CLEARANCE_PX, effectiveContainerHeight - panelHeight - BOTTOM_CLEARANCE_PX);
  const panelTop = Math.round(clamp(anchorY - panelHeight / 2, TOP_CLEARANCE_PX, maxPanelTop));
  const maxTabTop = Math.max(48, effectiveContainerHeight - 136);
  const tabTop = Math.round(clamp(anchorY - 36, 48, maxTabTop));

  const isRight = state.side === "right";
  const shortcutHint = getShortcutHint();
  const handleToggleOpen = () => {
    if (suppressTabClickRef.current) {
      suppressTabClickRef.current = false;
      return;
    }
    updateState((prev) => ({ ...prev, open: !prev.open }));
  };

  const mountedSet = new Set(mountedKeys);
  const hasMountedFrames = mountedKeys.length > 0;

  return (
    <div ref={anchorRef} className="pointer-events-none absolute inset-0 z-40 overflow-hidden">
      <div ref={dockRef} data-slot="plugin-sidebar-dock" data-side={state.side} data-open={state.open ? "true" : "false"}>
        {/* Collapsed edge handle — always reachable when panel is closed */}
        {!state.open && (
          <Tooltip>
            <TooltipTrigger
              render={
                <button
                  type="button"
                  data-testid="plugin-sidebar-dock-tab"
                  aria-expanded={false}
                  aria-label={t(($) => $.plugins.dock_open, { name: activeTarget.surface.name })}
                  onClick={handleToggleOpen}
                  onPointerDown={(e) => startVerticalDrag(e, { allowClickToggle: true })}
                  style={{ top: tabTop }}
                  className={cn(
                    "pointer-events-auto absolute flex flex-col items-center gap-1.5 border border-surface-border bg-surface-raised/95 px-1.5 py-2 text-muted-foreground shadow-floating backdrop-blur-sm transition-[background-color,color,transform] hover:bg-surface-hover hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring cursor-pointer select-none",
                    isRight
                      ? "right-0 rounded-l-lg border-r-0"
                      : "left-0 rounded-r-lg border-l-0",
                  )}
                />
              }
            >
              <Plug className="size-3.5 shrink-0" />
              <span
                className="max-h-24 truncate text-[11px] font-medium leading-none tracking-wide"
                style={{ writingMode: "vertical-rl" }}
              >
                {activeTarget.surface.name}
              </span>
            </TooltipTrigger>
            <TooltipContent side={isRight ? "left" : "right"}>
              <span>{t(($) => $.plugins.dock_open, { name: activeTarget.surface.name })}</span>
              <span className="ml-1.5 opacity-70">{shortcutHint}</span>
            </TooltipContent>
          </Tooltip>
        )}

        {/* Expanded panel — kept mounted after first open for zero-flicker toggle */}
        {(state.open || hasMountedFrames) && (
          <aside
            data-testid="plugin-sidebar-dock-panel"
            aria-label={activeTarget.surface.name}
            aria-hidden={!state.open}
            inert={!state.open}
            style={{
              top: panelTop,
              width: panelWidth,
              height: panelHeight,
              visibility: state.open ? "visible" : "hidden",
            }}
            className={cn(
              "absolute flex flex-col overflow-hidden bg-surface-raised shadow-floating ring-1 ring-floating-border transition-[opacity,translate] duration-150 ease-ui-out motion-reduce:transition-none",
              isRight ? "right-0 rounded-l-xl" : "left-0 rounded-r-xl",
              state.open
                ? "pointer-events-auto translate-x-0 opacity-100"
                : cn("pointer-events-none opacity-0", isRight ? "translate-x-4" : "-translate-x-4"),
            )}
          >
            {/* Inner horizontal resize handle */}
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label={t(($) => $.plugins.dock_resize)}
              onPointerDown={(e) => startResize(e, { horizontal: true })}
              className={cn(
                "absolute inset-y-2 z-20 w-1.5 cursor-ew-resize",
                isRight ? "left-0" : "right-0",
              )}
            />

            {/* Bottom vertical resize handle */}
            <div
              role="separator"
              aria-orientation="horizontal"
              aria-label={t(($) => $.plugins.dock_resize)}
              onPointerDown={(e) => startResize(e, { vertical: true })}
              className="absolute inset-x-3 bottom-0 z-20 h-1.5 cursor-ns-resize"
            />

            {/* Inner-bottom corner resize handle */}
            <div
              aria-hidden="true"
              onPointerDown={(e) => startResize(e, { horizontal: true, vertical: true })}
              className={cn(
                "absolute bottom-0 z-30 size-3",
                isRight ? "left-0 cursor-nesw-resize" : "right-0 cursor-nwse-resize",
              )}
            />

            {/* Header bar */}
            <div className="flex shrink-0 items-center justify-between gap-1 border-b border-surface-border px-2 py-1.5">
              <div className="flex min-w-0 items-center gap-1">
                <button
                  type="button"
                  aria-label={t(($) => $.plugins.dock_drag)}
                  title={t(($) => $.plugins.dock_drag)}
                  onPointerDown={(e) => startVerticalDrag(e, { allowClickToggle: false })}
                  className="flex size-5 shrink-0 cursor-ns-resize items-center justify-center rounded-sm text-muted-foreground/70 hover:bg-muted hover:text-foreground"
                >
                  <GripVertical className="size-3.5" />
                </button>

                {surfaces.length === 1 ? (
                  <div className="flex min-w-0 items-center gap-1.5 px-0.5" title={activeTarget.installation.name}>
                    <Plug className="size-3.5 shrink-0 text-muted-foreground" />
                    <span className="truncate text-label font-medium text-foreground">
                      {activeTarget.surface.name}
                    </span>
                  </div>
                ) : (
                  <div role="tablist" className="flex min-w-0 items-center gap-0.5 overflow-x-auto">
                    {surfaces.map((target) => {
                      const key = pluginSidebarPanelKey(target);
                      const isSelected = key === activeKey;
                      return (
                        <button
                          key={key}
                          type="button"
                          role="tab"
                          aria-selected={isSelected}
                          title={target.installation.name}
                          onClick={() => updateState((prev) => ({ ...prev, activeKey: key }))}
                          className={cn(
                            "shrink-0 rounded-md px-2 py-0.5 text-caption font-medium transition-colors",
                            isSelected
                              ? "bg-surface-selected text-foreground"
                              : "text-muted-foreground hover:bg-surface-hover hover:text-foreground",
                          )}
                        >
                          {target.surface.name}
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>

              <div className="flex shrink-0 items-center gap-0.5">
                <Tooltip>
                  <TooltipTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        className="text-muted-foreground"
                        aria-label={isRight ? t(($) => $.plugins.dock_left) : t(($) => $.plugins.dock_right)}
                        onClick={() =>
                          updateState((prev) => ({ ...prev, side: prev.side === "right" ? "left" : "right" }))
                        }
                      />
                    }
                  >
                    {isRight ? <PanelLeft className="size-3.5" /> : <PanelRight className="size-3.5" />}
                  </TooltipTrigger>
                  <TooltipContent side="bottom">
                    {isRight ? t(($) => $.plugins.dock_left) : t(($) => $.plugins.dock_right)}
                  </TooltipContent>
                </Tooltip>

                <Tooltip>
                  <TooltipTrigger
                    render={
                      <Button
                        variant={state.pinned ? "brandSubtle" : "ghost"}
                        size="icon-xs"
                        className={cn(!state.pinned && "text-muted-foreground")}
                        aria-pressed={state.pinned}
                        aria-label={state.pinned ? t(($) => $.plugins.dock_unpin) : t(($) => $.plugins.dock_pin)}
                        onClick={() => updateState((prev) => ({ ...prev, pinned: !prev.pinned }))}
                      />
                    }
                  >
                    {state.pinned ? <PinOff className="size-3.5" /> : <Pin className="size-3.5" />}
                  </TooltipTrigger>
                  <TooltipContent side="bottom">
                    {state.pinned ? t(($) => $.plugins.dock_unpin) : t(($) => $.plugins.dock_pin)}
                  </TooltipContent>
                </Tooltip>

                <Tooltip>
                  <TooltipTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-xs"
                        className="text-muted-foreground"
                        aria-label={t(($) => $.plugins.dock_close)}
                        onClick={() => updateState((prev) => ({ ...prev, open: false }))}
                      />
                    }
                  >
                    <X className="size-3.5" />
                  </TooltipTrigger>
                  <TooltipContent side="bottom">
                    <span>{t(($) => $.plugins.dock_close)}</span>
                    <span className="ml-1.5 opacity-70">{shortcutHint}</span>
                  </TooltipContent>
                </Tooltip>
              </div>
            </div>

            {/* Mounted plugin surface frames */}
            <div className="relative min-h-0 flex-1 overflow-hidden">
              {isInteracting && <div className="absolute inset-0 z-20" aria-hidden="true" />}
              {surfaces.map((target) => {
                const key = pluginSidebarPanelKey(target);
                if (!mountedSet.has(key)) return null;
                const isActive = key === activeKey;
                return (
                  <div
                    key={key}
                    aria-hidden={!isActive}
                    inert={!isActive}
                    className={cn("h-full w-full", !isActive && "hidden")}
                  >
                    <PluginSurfaceFrame
                      wsId={wsId}
                      installation={target.installation}
                      surface={target.surface}
                      fillHeight
                    />
                  </div>
                );
              })}
            </div>
          </aside>
        )}
      </div>
    </div>
  );
}

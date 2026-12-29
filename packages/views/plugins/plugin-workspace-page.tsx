"use client";

import { useCallback, useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { Blocks, Building2, LayoutGrid, Monitor, Plug, Sparkles, type IconComponent } from "@multica/ui/icons";
import { useFeatureEnabled } from "@multica/core/config";
import { PLUGINS_V1_FLAG } from "@multica/core/feature-flags";
import { issueRouteRef, useCurrentWorkspace, useWorkspacePaths } from "@multica/core/paths";
import { useIsGuest } from "@multica/core/permissions";
import { pluginInstallationsOptions } from "@multica/core/plugins";
import type { PluginInstallation, PluginSurface } from "@multica/core/types";
import { useT } from "../i18n";
import { useNavigation } from "../navigation";
import { isDesktopShell } from "../platform/local-directory";
import { PluginSurfaceFrame } from "./plugin-surface-frame";

export interface PluginWorkspacePageTarget {
  installation: PluginInstallation;
  surface: PluginSurface;
}

export function pluginWorkspacePageKey(target: PluginWorkspacePageTarget): string {
  return `${target.installation.id}:${target.surface.key}`;
}

/**
 * Collects `workspace_page` surfaces from enabled installations for the current
 * platform. Mirrors `collectSidebarPanelSurfaces` so rail entries and the page
 * route share one visibility contract.
 */
export function collectWorkspacePageSurfaces(
  installations: readonly PluginInstallation[],
  platform: "web" | "desktop",
): PluginWorkspacePageTarget[] {
  const targets: PluginWorkspacePageTarget[] = [];
  for (const installation of installations) {
    if (installation.enabled !== true) continue;
    for (const surface of installation.surfaces ?? []) {
      if (surface.type !== "workspace_page") continue;
      const platforms = surface.platforms ?? [];
      if (platforms.length > 0 && !platforms.includes(platform)) continue;
      targets.push({ installation, surface });
    }
  }
  return targets;
}

const SURFACE_ICONS: Record<string, IconComponent> = {
  plug: Plug,
  gamepad: Blocks,
  building: Building2,
  sparkles: Sparkles,
  monitor: Monitor,
  "layout-grid": LayoutGrid,
};

export function resolvePluginSurfaceIcon(icon?: string): IconComponent {
  if (!icon) return Plug;
  return SURFACE_ICONS[icon] ?? Plug;
}

export function useWorkspacePluginPages(wsId: string | undefined, guest: boolean): PluginWorkspacePageTarget[] {
  const pluginsEnabled = useFeatureEnabled(PLUGINS_V1_FLAG, false);
  const currentWorkspace = useCurrentWorkspace();
  const isPeer = currentWorkspace?.id === wsId && currentWorkspace?.is_peer === true;
  const platform = isDesktopShell() ? "desktop" : "web";
  const { data } = useQuery({
    ...pluginInstallationsOptions(wsId ?? ""),
    enabled: pluginsEnabled && !guest && !isPeer && !!wsId,
  });
  return useMemo(
    () => (pluginsEnabled && !guest && !isPeer ? collectWorkspacePageSurfaces(data?.plugins ?? [], platform) : []),
    [data, guest, isPeer, platform, pluginsEnabled],
  );
}

export function PluginWorkspacePage({
  installationId,
  surfaceKey,
}: {
  installationId: string;
  surfaceKey: string;
}) {
  const { t } = useT("issues");
  const pluginsEnabled = useFeatureEnabled(PLUGINS_V1_FLAG, false);
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const isPeer = workspace?.is_peer === true;
  const isGuest = useIsGuest(wsId || undefined);
  const platform = isDesktopShell() ? "desktop" : "web";
  const p = useWorkspacePaths();
  const { push } = useNavigation();

  const { data, isPending } = useQuery({
    ...pluginInstallationsOptions(wsId),
    enabled: pluginsEnabled && !isGuest && !isPeer && wsId.length > 0,
  });

  const target = useMemo(() => {
    if (!pluginsEnabled || isGuest || isPeer) return null;
    const surfaces = collectWorkspacePageSurfaces(data?.plugins ?? [], platform);
    return (
      surfaces.find(
        (entry) => entry.installation.id === installationId && entry.surface.key === surfaceKey,
      ) ?? null
    );
  }, [data, installationId, isGuest, isPeer, platform, pluginsEnabled, surfaceKey]);

  const handleNavigate = useCallback(
    (issueRef: string) => {
      push(p.issueDetail(issueRouteRef({ id: issueRef, identifier: issueRef })));
    },
    [p, push],
  );

  if (!pluginsEnabled || isGuest || isPeer) {
    return (
      <div className="flex h-full flex-1 items-center justify-center px-6 text-caption text-muted-foreground">
        {t(($) => $.plugins.surface_unavailable, { name: surfaceKey })}
      </div>
    );
  }

  if (isPending && !target) {
    return (
      <div className="flex h-full flex-1 items-center justify-center px-6 text-caption text-muted-foreground">
        {t(($) => $.plugins.surface_loading, { name: surfaceKey })}
      </div>
    );
  }

  if (!target) {
    return (
      <div className="flex h-full flex-1 items-center justify-center px-6 text-caption text-muted-foreground">
        {t(($) => $.plugins.surface_unavailable, { name: surfaceKey })}
      </div>
    );
  }

  return (
    <div data-slot="plugin-workspace-page" className="flex h-full min-h-0 flex-1 flex-col overflow-hidden">
      <PluginSurfaceFrame
        wsId={wsId}
        installation={target.installation}
        surface={target.surface}
        fillHeight
        onNavigate={handleNavigate}
        className="h-full flex-1"
      />
    </div>
  );
}

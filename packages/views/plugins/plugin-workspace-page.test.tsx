import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { configStore } from "@multica/core/config";
import { PLUGINS_V1_FLAG } from "@multica/core/feature-flags";
import type { PluginInstallation } from "@multica/core/types";
import { renderWithI18n } from "../test/i18n";
import {
  PluginWorkspacePage,
  collectWorkspacePageSurfaces,
  resolvePluginSurfaceIcon,
} from "./plugin-workspace-page";

const mocks = vi.hoisted(() => ({
  installations: [] as PluginInstallation[],
  push: vi.fn(),
  lastOnNavigate: undefined as ((ref: string) => void) | undefined,
  isGuest: false,
  isDesktop: false,
}));

vi.mock("@multica/core/paths", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/paths")>();
  return {
    ...actual,
    useCurrentWorkspace: () => ({ id: "ws-1", name: "Acme", slug: "acme" }),
    useWorkspacePaths: () => actual.paths.workspace("acme"),
  };
});
vi.mock("@multica/core/permissions", () => ({
  useIsGuest: () => mocks.isGuest,
}));
vi.mock("@multica/core/plugins", () => ({
  pluginInstallationsOptions: (wsId: string) => ({
    queryKey: ["plugins", wsId, "installations"],
    queryFn: async () => ({ plugins: mocks.installations }),
  }),
}));
vi.mock("../navigation", () => ({
  useNavigation: () => ({ pathname: "/acme/plugins/inst-1/studio", push: mocks.push }),
}));
vi.mock("../platform/local-directory", () => ({
  isDesktopShell: () => mocks.isDesktop,
}));
vi.mock("./plugin-surface-frame", () => ({
  PluginSurfaceFrame: ({
    surface,
    onNavigate,
  }: {
    surface: { name: string };
    onNavigate?: (ref: string) => void;
  }) => {
    mocks.lastOnNavigate = onNavigate;
    return <div data-testid="mock-plugin-frame">{surface.name}</div>;
  },
}));

function makeInstallation(overrides: Partial<PluginInstallation> = {}): PluginInstallation {
  return {
    id: "inst-1",
    plugin_key: "lviylab.pixel-studio",
    name: "工作室",
    version: "1.0.0",
    package_version_id: "ver-1",
    enabled: true,
    granted_scopes: ["tasks:read", "issues:read", "agents:read"],
    config_schema: [],
    config: {},
    configured_secrets: [],
    surfaces: [
      {
        key: "studio",
        type: "workspace_page",
        name: "工作室",
        icon: "gamepad",
        entry: "ui/main.js",
        platforms: ["web", "desktop"],
      },
    ],
    hooks: [],
    resources: [],
    created_at: "2026-12-24T00:00:00Z",
    updated_at: "2026-12-24T00:00:00Z",
    ...overrides,
  };
}

function wrap(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(["plugins", "ws-1", "installations"], { plugins: mocks.installations });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe("collectWorkspacePageSurfaces", () => {
  it("filters disabled installations, non-workspace_page surfaces, and mismatched platforms", () => {
    const enabled = makeInstallation();
    const disabled = makeInstallation({ id: "inst-2", enabled: false });
    const desktopOnly = makeInstallation({
      id: "inst-3",
      surfaces: [
        { key: "desk", type: "workspace_page", name: "Desktop Studio", entry: "ui/main.js", platforms: ["desktop"] },
        { key: "side", type: "sidebar_panel", name: "Side", entry: "ui/side.js", platforms: ["web"] },
      ],
    });

    expect(collectWorkspacePageSurfaces([enabled, disabled, desktopOnly], "web").map((t) => t.surface.key)).toEqual([
      "studio",
    ]);
    expect(collectWorkspacePageSurfaces([enabled, disabled, desktopOnly], "desktop").map((t) => t.surface.key)).toEqual(
      ["studio", "desk"],
    );
  });

  it("falls back to Plug icon for unknown icon keys", () => {
    expect(resolvePluginSurfaceIcon("unknown")).toBe(resolvePluginSurfaceIcon(undefined));
    expect(resolvePluginSurfaceIcon("gamepad")).not.toBe(resolvePluginSurfaceIcon("building"));
  });
});

describe("PluginWorkspacePage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.installations = [makeInstallation()];
    mocks.lastOnNavigate = undefined;
    mocks.isGuest = false;
    mocks.isDesktop = false;
    configStore.getState().setFeatureFlags({ [PLUGINS_V1_FLAG]: true });
  });

  afterEach(() => {
    configStore.getState().setFeatureFlags({ [PLUGINS_V1_FLAG]: false });
  });

  it("mounts the surface frame and routes ui.navigate into workspace issue detail", () => {
    renderWithI18n(wrap(<PluginWorkspacePage installationId="inst-1" surfaceKey="studio" />));
    expect(screen.getByTestId("mock-plugin-frame")).toHaveTextContent("工作室");

    mocks.lastOnNavigate?.("LVIY-723");
    expect(mocks.push).toHaveBeenCalledWith("/acme/issues/LVIY-723");
  });

  it("shows unavailable state when the plugin is disabled or flag is off", () => {
    mocks.installations = [makeInstallation({ enabled: false })];
    const { unmount } = renderWithI18n(wrap(<PluginWorkspacePage installationId="inst-1" surfaceKey="studio" />));
    expect(screen.queryByTestId("mock-plugin-frame")).not.toBeInTheDocument();
    unmount();

    mocks.installations = [makeInstallation()];
    configStore.getState().setFeatureFlags({ [PLUGINS_V1_FLAG]: false });
    renderWithI18n(wrap(<PluginWorkspacePage installationId="inst-1" surfaceKey="studio" />));
    expect(screen.queryByTestId("mock-plugin-frame")).not.toBeInTheDocument();
  });
});

import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import enCommon from "../locales/en/common.json";
import enIssues from "../locales/en/issues.json";

const data = vi.hoisted(() => ({
  installed: { plugins: [] as Array<Record<string, unknown>> },
  launch: {
    url: "https://plugin-content.example.test/plugin-surfaces/opaque",
    bridge_token: "single-use-proof",
    version: "1.0.0",
    digest: "abc",
  } as Record<string, unknown> | null,
  flagEnabled: true,
  isGuest: false,
  isDesktop: false,
}));

vi.mock("@tanstack/react-query", () => ({
  useQuery: (options: { queryKey?: readonly unknown[]; enabled?: boolean }) => {
    if (options?.enabled === false) {
      return { data: undefined, isPending: false, isError: false };
    }
    return options?.queryKey?.[0] === "surface"
      ? { data: data.launch, isPending: false, isError: data.launch === null }
      : { data: data.installed, isLoading: false, isError: false };
  },
}));
vi.mock("@multica/core/plugins", () => ({
  pluginInstallationsOptions: () => ({ queryKey: ["plugins"] }),
  pluginSurfaceLaunchOptions: (_wsId: string, installationId: string, surfaceKey: string) => ({
    queryKey: ["surface", installationId, surfaceKey],
  }),
}));
vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "workspace-1", name: "Acme", slug: "acme" }),
}));
vi.mock("@multica/core/config", () => ({ useFeatureEnabled: () => data.flagEnabled }));
vi.mock("@multica/core/permissions", () => ({ useIsGuest: () => data.isGuest }));
vi.mock("../platform/local-directory", () => ({ isDesktopShell: () => data.isDesktop }));

import {
  PluginSidebarDock,
  SIDEBAR_DOCK_STORAGE_KEY,
  collectSidebarPanelSurfaces,
} from "./plugin-sidebar-dock";

const TEST_RESOURCES = { en: { common: enCommon, issues: enIssues } };

function Wrapper({ children }: { children: ReactNode }) {
  return <I18nProvider locale="en" resources={TEST_RESOURCES}>{children}</I18nProvider>;
}

function installation(overrides: Record<string, unknown> = {}) {
  return {
    id: "installation-1",
    plugin_key: "lviylab.sticky-note",
    name: "Sticky Note",
    version: "1.0.0",
    package_version_id: "version-1",
    enabled: true,
    granted_scopes: ["storage:user"],
    config_schema: [],
    config: {},
    configured_secrets: [],
    surfaces: [
      { key: "note", type: "sidebar_panel", name: "便签", entry: "ui/main.js", platforms: ["web", "desktop"] },
    ],
    hooks: [],
    resources: [],
    created_at: "",
    updated_at: "",
    ...overrides,
  };
}

describe("PluginSidebarDock", () => {
  beforeEach(() => {
    window.localStorage.clear();
    data.installed.plugins = [];
    data.launch = {
      url: "https://plugin-content.example.test/plugin-surfaces/opaque",
      bridge_token: "single-use-proof",
      version: "1.0.0",
      digest: "abc",
    };
    data.flagEnabled = true;
    data.isGuest = false;
    data.isDesktop = false;
  });

  it("renders nothing when the plugins feature flag is disabled", () => {
    data.flagEnabled = false;
    data.installed.plugins = [installation()];
    const { container } = render(<PluginSidebarDock />, { wrapper: Wrapper });
    expect(container).toBeEmptyDOMElement();
  });

  it("renders nothing for guest members", () => {
    data.isGuest = true;
    data.installed.plugins = [installation()];
    const { container } = render(<PluginSidebarDock />, { wrapper: Wrapper });
    expect(container).toBeEmptyDOMElement();
  });

  it("ignores disabled plugins, non-sidebar surfaces, and excluded platforms", () => {
    const filtered = collectSidebarPanelSurfaces(
      [
        installation({ id: "disabled", enabled: false }) as never,
        installation({
          id: "wrong-type",
          surfaces: [{ key: "panel", type: "issue_panel", name: "Issue", entry: "ui/main.js", platforms: [] }],
        }) as never,
        installation({
          id: "desktop-only",
          surfaces: [{ key: "desk", type: "sidebar_panel", name: "Desk", entry: "ui/main.js", platforms: ["desktop"] }],
        }) as never,
      ],
      "web",
    );
    expect(filtered).toEqual([]);

    data.installed.plugins = [
      installation({ enabled: false }),
      installation({
        id: "desktop-only",
        surfaces: [{ key: "desk", type: "sidebar_panel", name: "Desk", entry: "ui/main.js", platforms: ["desktop"] }],
      }),
    ];
    const { container } = render(<PluginSidebarDock />, { wrapper: Wrapper });
    expect(container).toBeEmptyDOMElement();
  });

  it("lazy-loads the iframe on first open and keeps it mounted across collapse/expand", () => {
    data.installed.plugins = [installation()];
    render(<PluginSidebarDock />, { wrapper: Wrapper });

    // Collapsed by default: edge tab visible, iframe not mounted yet.
    const tab = screen.getByTestId("plugin-sidebar-dock-tab");
    expect(tab).toBeVisible();
    expect(screen.queryByTitle("Sticky Note — 便签")).not.toBeInTheDocument();

    // Expand: mounts the fillHeight iframe with the opaque inner sandbox.
    fireEvent.click(tab);
    const frame = screen.getByTitle("Sticky Note — 便签");
    expect(frame).toBeVisible();
    expect(frame).toHaveAttribute("sandbox", "allow-scripts allow-same-origin");
    expect(frame.style.height).toBe("");
    const srcdoc = frame.getAttribute("srcdoc") ?? "";
    expect(srcdoc).toContain('child.setAttribute("sandbox", "allow-scripts")');

    // Collapse: keeps exact iframe DOM node mounted (hidden) for instant reopen.
    fireEvent.click(screen.getByRole("button", { name: "Collapse panel" }));
    expect(screen.getByTitle("Sticky Note — 便签")).toBe(frame);
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "true");

    // Reopen: same iframe instance becomes visible again.
    fireEvent.click(screen.getByTestId("plugin-sidebar-dock-tab"));
    expect(screen.getByTitle("Sticky Note — 便签")).toBe(frame);
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");
  });

  it("collapses on outside click when unpinned, and stays open when pinned", () => {
    data.installed.plugins = [installation()];
    render(
      <div>
        <button type="button">Outside target</button>
        <PluginSidebarDock />
      </div>,
      { wrapper: Wrapper },
    );

    fireEvent.click(screen.getByTestId("plugin-sidebar-dock-tab"));
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");

    // Unpinned: clicking outside collapses the dock.
    fireEvent.pointerDown(screen.getByRole("button", { name: "Outside target" }));
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "true");

    // Reopen and pin: clicking outside keeps the dock open.
    fireEvent.click(screen.getByTestId("plugin-sidebar-dock-tab"));
    fireEvent.click(screen.getByRole("button", { name: "Pin panel open" }));
    expect(screen.getByRole("button", { name: "Unpin panel" })).toHaveAttribute("aria-pressed", "true");

    fireEvent.pointerDown(screen.getByRole("button", { name: "Outside target" }));
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");
  });

  it("switches dock side and persists dock preferences across remounts", () => {
    data.installed.plugins = [installation()];
    const { unmount } = render(<PluginSidebarDock />, { wrapper: Wrapper });

    fireEvent.click(screen.getByTestId("plugin-sidebar-dock-tab"));
    fireEvent.click(screen.getByRole("button", { name: "Dock to left edge" }));
    fireEvent.click(screen.getByRole("button", { name: "Pin panel open" }));

    const saved = JSON.parse(window.localStorage.getItem(SIDEBAR_DOCK_STORAGE_KEY) ?? "{}");
    expect(saved.side).toBe("left");
    expect(saved.open).toBe(true);
    expect(saved.pinned).toBe(true);

    unmount();
    render(<PluginSidebarDock />, { wrapper: Wrapper });
    const panel = screen.getByTestId("plugin-sidebar-dock-panel");
    expect(panel).toHaveAttribute("aria-hidden", "false");
    expect(screen.getByRole("button", { name: "Dock to right edge" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Unpin panel" })).toHaveAttribute("aria-pressed", "true");
  });

  it("toggles with Cmd/Ctrl+. and collapses unpinned panel on Escape", () => {
    data.installed.plugins = [installation()];
    render(<PluginSidebarDock />, { wrapper: Wrapper });

    fireEvent.keyDown(document, { key: ".", ctrlKey: true });
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "true");

    fireEvent.keyDown(document, { key: ".", metaKey: true });
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");

    // Pinned ignores Escape.
    fireEvent.click(screen.getByRole("button", { name: "Pin panel open" }));
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.getByTestId("plugin-sidebar-dock-panel")).toHaveAttribute("aria-hidden", "false");
  });

  it("supports switching between multiple sidebar_panel surfaces", () => {
    data.installed.plugins = [
      installation({
        id: "inst-1",
        name: "Sticky Note",
        surfaces: [{ key: "note", type: "sidebar_panel", name: "便签", entry: "ui/main.js", platforms: [] }],
      }),
      installation({
        id: "inst-2",
        plugin_key: "lviylab.quick-links",
        name: "Quick Links",
        surfaces: [{ key: "links", type: "sidebar_panel", name: "快捷链接", entry: "ui/links.js", platforms: [] }],
      }),
    ];

    render(<PluginSidebarDock />, { wrapper: Wrapper });
    fireEvent.click(screen.getByTestId("plugin-sidebar-dock-tab"));

    const firstFrame = screen.getByTitle("Sticky Note — 便签");
    expect(firstFrame).toBeInTheDocument();

    fireEvent.click(screen.getByRole("tab", { name: "快捷链接" }));
    expect(screen.getByTitle("Quick Links — 快捷链接")).toBeInTheDocument();
    // First surface stays mounted in the DOM when switching tabs.
    expect(screen.getByTitle("Sticky Note — 便签")).toBe(firstFrame);
  });
});

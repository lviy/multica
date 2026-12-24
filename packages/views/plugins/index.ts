export { PluginPanelSection } from "./plugin-panel-section";
export {
  PluginSidebarDock,
  collectSidebarPanelSurfaces,
  pluginSidebarPanelKey,
  SIDEBAR_DOCK_STORAGE_KEY,
} from "./plugin-sidebar-dock";
export type { PluginSidebarTarget, SidebarDockSide, SidebarDockState } from "./plugin-sidebar-dock";
export { PluginSurfaceFrame } from "./plugin-surface-frame";
export {
  PluginWorkspacePage,
  collectWorkspacePageSurfaces,
  pluginWorkspacePageKey,
  resolvePluginSurfaceIcon,
} from "./plugin-workspace-page";
export type { PluginWorkspacePageTarget } from "./plugin-workspace-page";
export { buildSurfaceFrameDocument } from "./surface-document";
export {
  PluginHookMenuItems,
  collectManualHookActions,
  pluginHookActionKey,
  usePluginHookActions,
  useRunPluginHook,
} from "./plugin-hook-actions";
export type { PluginHookAction } from "./plugin-hook-actions";
export {
  PluginModalMenuItems,
  PluginModalSurface,
  collectModalSurfaces,
  pluginModalKey,
  usePluginModalSurfaces,
} from "./plugin-modal-surface";
export type { PluginModalTarget } from "./plugin-modal-surface";
export { PluginHookActivity, PluginScheduleActivity, summarizeInvocations } from "./plugin-hook-activity";
export { PluginMCPApproval, mcpHooks, initialSelection } from "./plugin-mcp-approval";

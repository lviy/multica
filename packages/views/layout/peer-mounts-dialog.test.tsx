import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { toast } from "sonner";
import { setApiInstance } from "@multica/core/api";
import type { ApiClient } from "@multica/core/api/client";
import type { PeerMount, Workspace } from "@multica/core/types";
import { renderWithI18n } from "../test/i18n";
import { PeerMountsDialog } from "./peer-mounts-dialog";

const navigation = vi.hoisted(() => ({ push: vi.fn() }));
vi.mock("../navigation", () => ({ useNavigation: () => navigation }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const workspace = (slug: string, isPeer = false): Workspace => ({
  id: `${slug}-id`,
  name: slug,
  slug,
  description: null,
  context: null,
  settings: {},
  repos: [],
  issue_prefix: "REM",
  avatar_url: null,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
  is_peer: isPeer,
});

const mount: PeerMount = {
  id: "mount-1",
  remote_server_url: "https://host.example",
  remote_workspace_id: "remote-id",
  remote_workspace_slug: "remote-lab",
  local_slug: "remote-lab",
  remote_workspace_name: "Remote Lab",
  remote_issue_prefix: "REM",
  remote_description: null,
  remote_avatar_url: null,
  role: "member",
  access_mode: "read_only",
  allow_agent_read: false,
  status: "connected",
  last_error: null,
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-01T00:00:00Z",
};

function renderDialog(
  qc: QueryClient,
  props: {
    onOpenChange?: (open: boolean) => void;
    currentWorkspace?: Workspace;
    workspaces?: Workspace[];
  } = {},
) {
  function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
  }
  const currentWorkspace = props.currentWorkspace ?? workspace("local");
  const workspaces = props.workspaces ?? [currentWorkspace];
  return renderWithI18n(
    <Wrapper>
      <PeerMountsDialog
        open
        onOpenChange={props.onOpenChange ?? vi.fn()}
        currentWorkspace={currentWorkspace}
        workspaces={workspaces}
      />
    </Wrapper>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("PeerMountsDialog", () => {
  it("connects with the locked request shape and opens the mounted Lab", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listPeerMounts = vi.fn().mockResolvedValue([]);
    const connectPeerMount = vi.fn().mockResolvedValue(mount);
    setApiInstance({ listPeerMounts, connectPeerMount } as unknown as ApiClient);
    const onOpenChange = vi.fn();
    const user = userEvent.setup();
    renderDialog(qc, { onOpenChange });

    fireEvent.change(screen.getByLabelText("Pairing code"), { target: { value: " mpeer1_code " } });
    fireEvent.change(screen.getByLabelText("Local slug (optional)"), { target: { value: " team-remote " } });
    await user.click(screen.getByRole("checkbox"));
    await user.click(screen.getByRole("button", { name: "Connect" }));

    await waitFor(() => expect(connectPeerMount).toHaveBeenCalledWith({
      pairing_code: "mpeer1_code",
      local_slug: "team-remote",
      allow_agent_read: true,
    }));
    await waitFor(() => expect(navigation.push).toHaveBeenCalledWith("/remote-lab/issues"));
    expect(onOpenChange).toHaveBeenCalledWith(false);
    qc.clear();
  });

  it("updates Agent read access and disconnects back to a local workspace", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const listPeerMounts = vi.fn().mockResolvedValue([mount]);
    const updatePeerMount = vi.fn().mockResolvedValue({ ...mount, allow_agent_read: true });
    const disconnectPeerMount = vi.fn().mockResolvedValue(undefined);
    setApiInstance({ listPeerMounts, updatePeerMount, disconnectPeerMount } as unknown as ApiClient);
    const onOpenChange = vi.fn();
    const user = userEvent.setup();
    renderDialog(qc, {
      onOpenChange,
      currentWorkspace: workspace("remote-lab", true),
      workspaces: [workspace("local"), workspace("remote-lab", true)],
    });

    await user.click(screen.getByRole("tab", { name: "Connected Labs" }));
    expect(await screen.findByText("Remote Lab")).toBeInTheDocument();
    expect(screen.getByText("https://host.example")).toBeInTheDocument();
    expect(screen.getByText(/Read only/)).toBeInTheDocument();

    await user.click(screen.getByRole("switch", { name: "Allow local Agent reads" }));
    await waitFor(() => expect(updatePeerMount).toHaveBeenCalledWith("mount-1", { allow_agent_read: true }));

    await user.click(screen.getByRole("button", { name: "Disconnect" }));
    await waitFor(() => expect(disconnectPeerMount).toHaveBeenCalledWith("mount-1"));
    await waitFor(() => expect(navigation.push).toHaveBeenCalledWith("/local/issues"));
    expect(onOpenChange).toHaveBeenCalledWith(false);
    qc.clear();
  });

  it("still surfaces error toast if dialog unmounts before allow_agent_read settles", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let rejectUpdate!: (err: Error) => void;
    const listPeerMounts = vi.fn().mockResolvedValue([mount]);
    const updatePeerMount = vi.fn().mockImplementation(
      () => new Promise((_, reject) => { rejectUpdate = reject; }),
    );
    setApiInstance({ listPeerMounts, updatePeerMount } as unknown as ApiClient);
    const user = userEvent.setup();
    const view = renderDialog(qc);

    await user.click(screen.getByRole("tab", { name: "Connected Labs" }));
    await screen.findByText("Remote Lab");
    await user.click(screen.getByRole("switch", { name: "Allow local Agent reads" }));
    view.unmount();

    rejectUpdate(new Error("boom"));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("boom"));
    qc.clear();
  });
});

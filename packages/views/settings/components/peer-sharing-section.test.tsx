import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { setApiInstance } from "@multica/core/api";
import type { ApiClient } from "@multica/core/api/client";
import type { PeerGrant, PeerInvite } from "@multica/core/types";
import { renderWithI18n } from "../../test/i18n";
import { PeerSharingSection } from "./peer-sharing-section";

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const invite: PeerInvite = {
  id: "invite-1",
  workspace_id: "ws-1",
  invitee_email: "pending@example.com",
  role: "member",
  access_mode: "read_write",
  status: "pending",
  expires_at: "2026-01-02T00:00:00Z",
  created_at: "2026-01-01T00:00:00Z",
};

const grant: PeerGrant = {
  id: "grant-1",
  workspace_id: "ws-1",
  user_id: "user-2",
  invitee_email: "connected@example.com",
  peer_instance_name: "Colleague Multica",
  role: "member",
  access_mode: "read_only",
  token_prefix: "mpt_prefix",
  last_used_at: null,
  revoked_at: null,
  created_at: "2026-01-01T00:00:00Z",
};

function renderSection(qc: QueryClient) {
  function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
  }
  return renderWithI18n(<Wrapper><PeerSharingSection workspaceId="ws-1" /></Wrapper>);
}

beforeEach(() => {
  vi.clearAllMocks();
});

describe("PeerSharingSection", () => {
  it("creates an invite and shows its one-time pairing code", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const createPeerInvite = vi.fn().mockResolvedValue({
      ...invite,
      id: "invite-2",
      invitee_email: "new@example.com",
      role: "guest",
      access_mode: "read_only",
      pairing_code: "mpeer1_secret",
    });
    setApiInstance({
      listPeerInvites: vi.fn().mockResolvedValue([]),
      listPeerGrants: vi.fn().mockResolvedValue([]),
      createPeerInvite,
    } as unknown as ApiClient);
    const user = userEvent.setup();
    renderSection(qc);

    fireEvent.change(screen.getByLabelText("Invitee email"), { target: { value: "new@example.com" } });
    fireEvent.change(screen.getByLabelText("Role"), { target: { value: "guest" } });
    fireEvent.change(screen.getByLabelText("Access"), { target: { value: "read_only" } });
    await user.click(screen.getByRole("button", { name: "Generate pairing code" }));

    await waitFor(() => expect(createPeerInvite).toHaveBeenCalledWith("ws-1", {
      invitee_email: "new@example.com",
      role: "guest",
      access_mode: "read_only",
    }));
    expect(await screen.findByText("mpeer1_secret")).toBeInTheDocument();
    expect(screen.getByText("One-time pairing code")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy" })).toBeInTheDocument();
    qc.clear();
  });

  it("lists pending invites and connected grants and revokes them", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const revokePeerInvite = vi.fn().mockResolvedValue(undefined);
    const revokePeerGrant = vi.fn().mockResolvedValue(undefined);
    setApiInstance({
      listPeerInvites: vi.fn().mockResolvedValue([invite]),
      listPeerGrants: vi.fn().mockResolvedValue([grant]),
      revokePeerInvite,
      revokePeerGrant,
    } as unknown as ApiClient);
    const user = userEvent.setup();
    renderSection(qc);

    expect(await screen.findByText("pending@example.com")).toBeInTheDocument();
    expect(screen.getByText("connected@example.com")).toBeInTheDocument();
    expect(screen.getByText("Colleague Multica · Read only · Never used")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Revoke P2P invite for pending@example.com" }));
    await waitFor(() => expect(revokePeerInvite).toHaveBeenCalledWith("ws-1", "invite-1"));
    await user.click(screen.getByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(revokePeerGrant).toHaveBeenCalledWith("ws-1", "grant-1"));
    qc.clear();
  });
});

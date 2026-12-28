// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiClient } from "./client";

function stubFetchJson(body: unknown, status = 200) {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(
    new Response(typeof body === "string" ? body : JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  ));
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("P2P API response schemas", () => {
  it("falls back to empty lists for malformed invite, grant, and mount lists", async () => {
    const client = new ApiClient("https://api.example.test");
    stubFetchJson({ invalid: true });
    await expect(client.listPeerInvites("ws-1")).resolves.toEqual([]);
    stubFetchJson({ invalid: true });
    await expect(client.listPeerGrants("ws-1")).resolves.toEqual([]);
    stubFetchJson({ invalid: true });
    await expect(client.listPeerMounts()).resolves.toEqual([]);
  });

  it("rejects malformed invite creation responses without a one-time code", async () => {
    const client = new ApiClient("https://api.example.test");
    stubFetchJson({
      id: 42,
      role: "owner",
      access_mode: "admin",
      expires_at: 123,
      pairing_code: false,
    });
    await expect(client.createPeerInvite("ws-1", {
      invitee_email: "peer@example.com",
      role: "guest",
      access_mode: "read_only",
    })).rejects.toThrow("Invalid peer invite response");
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toBe("https://api.example.test/api/workspaces/ws-1/peer/invites");
    expect(vi.mocked(fetch).mock.calls[0]?.[1]).toMatchObject({
      method: "POST",
      body: JSON.stringify({ invitee_email: "peer@example.com", role: "guest", access_mode: "read_only" }),
    });
  });

  it("rejects malformed mount mutations before cache or navigation updates", async () => {
    const client = new ApiClient("https://api.example.test");
    stubFetchJson({
      id: 99,
      role: "owner",
      access_mode: "write",
      allow_agent_read: "yes",
      status: "healthy",
      remote_description: 123,
      last_error: false,
    });
    await expect(client.connectPeerMount({ pairing_code: "mpeer1_code", allow_agent_read: true }))
      .rejects.toThrow("Invalid peer mount response");
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toBe("https://api.example.test/api/peer/mounts/connect");

    stubFetchJson({ id: "mount-1", allow_agent_read: true, status: "connected" });
    const updated = await client.updatePeerMount("mount-1", { allow_agent_read: true });
    expect(updated.allow_agent_read).toBe(true);
    expect(updated.status).toBe("connected");
    expect(vi.mocked(fetch).mock.calls[0]?.[0]).toBe("https://api.example.test/api/peer/mounts/mount-1");
    expect(vi.mocked(fetch).mock.calls[0]?.[1]).toMatchObject({
      method: "PATCH",
      body: JSON.stringify({ allow_agent_read: true }),
    });
  });

  it("preserves valid peer metadata while repairing malformed optional fields", async () => {
    const client = new ApiClient("https://api.example.test");
    stubFetchJson([{
      id: "mount-1",
      remote_server_url: "https://host.example",
      remote_workspace_id: "remote-id",
      remote_workspace_slug: "remote-lab",
      local_slug: "remote-lab",
      remote_workspace_name: "Remote Lab",
      remote_issue_prefix: "REM",
      role: "guest",
      access_mode: "read_only",
      allow_agent_read: true,
      status: "connected",
      last_error: 123,
    }]);
    const mounts = await client.listPeerMounts();
    expect(mounts).toHaveLength(1);
    expect(mounts[0]).toMatchObject({
      id: "mount-1",
      remote_workspace_name: "Remote Lab",
      role: "guest",
      access_mode: "read_only",
      allow_agent_read: true,
      status: "connected",
      last_error: null,
    });
  });
});

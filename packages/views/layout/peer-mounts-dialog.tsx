"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Loader2, Network, Unplug } from "@multica/ui/icons";
import { toast } from "sonner";
import type { PeerMount, Workspace } from "@multica/core/types";
import { paths } from "@multica/core/paths";
import { peerMountListOptions } from "@multica/core/workspace/queries";
import {
  useConnectPeerMount,
  useDisconnectPeerMount,
  useUpdatePeerMount,
} from "@multica/core/workspace/mutations";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Checkbox } from "@multica/ui/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { Switch } from "@multica/ui/components/ui/switch";
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from "@multica/ui/components/ui/tabs";
import { useT } from "../i18n";
import { useNavigation } from "../navigation";

export function PeerMountsDialog({
  open,
  onOpenChange,
  currentWorkspace,
  workspaces,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  currentWorkspace: Workspace;
  workspaces: Workspace[];
}) {
  const { t } = useT("layout");
  const navigation = useNavigation();
  const [pairingCode, setPairingCode] = useState("");
  const [localSlug, setLocalSlug] = useState("");
  const [allowAgentRead, setAllowAgentRead] = useState(false);
  const mountsQuery = useQuery({ ...peerMountListOptions(), enabled: open });
  const connect = useConnectPeerMount();
  const update = useUpdatePeerMount();
  const disconnect = useDisconnectPeerMount();
  const mounts = mountsQuery.data ?? [];
  const busy = connect.isPending || update.isPending || disconnect.isPending;

  const connectMount = async () => {
    if (!pairingCode.trim()) return;
    try {
      const mount = await connect.mutateAsync({
        pairing_code: pairingCode.trim(),
        local_slug: localSlug.trim() || undefined,
        allow_agent_read: allowAgentRead,
      });
      setPairingCode("");
      setLocalSlug("");
      setAllowAgentRead(false);
      toast.success(t(($) => $.rail.peer.connected_success, { name: mount.remote_workspace_name }));
      onOpenChange(false);
      navigation.push(paths.workspace(mount.local_slug).issues());
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t(($) => $.rail.peer.connect_failed));
    }
  };

  const updateAgentRead = (mount: PeerMount, checked: boolean) => {
    void update
      .mutateAsync({ mountId: mount.id, allow_agent_read: checked })
      .catch((error) => {
        toast.error(error instanceof Error ? error.message : t(($) => $.rail.peer.update_failed));
      });
  };

  const disconnectMount = async (mount: PeerMount) => {
    try {
      await disconnect.mutateAsync(mount.id);
      toast.success(t(($) => $.rail.peer.disconnected_success, { name: mount.remote_workspace_name }));
      if (currentWorkspace.slug === mount.local_slug) {
        const fallback = workspaces.find((workspace) => !workspace.is_peer && workspace.id !== currentWorkspace.id);
        onOpenChange(false);
        navigation.push(fallback ? paths.workspace(fallback.slug).issues() : paths.root());
      }
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t(($) => $.rail.peer.disconnect_failed));
    }
  };

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!busy) onOpenChange(next); }}>
      <DialogContent className="sm:max-w-xl" showCloseButton={!busy}>
        <DialogHeader>
          <DialogTitle>{t(($) => $.rail.peer.title)}</DialogTitle>
          <DialogDescription>{t(($) => $.rail.peer.description)}</DialogDescription>
        </DialogHeader>
        <Tabs defaultValue="connect">
          <TabsList className="grid w-full grid-cols-2">
            <TabsTrigger value="connect">{t(($) => $.rail.peer.connect_tab)}</TabsTrigger>
            <TabsTrigger value="connected">{t(($) => $.rail.peer.connected_tab)}</TabsTrigger>
          </TabsList>
          <TabsContent value="connect" className="pt-2">
            <form
              className="space-y-4"
              onSubmit={(event) => {
                event.preventDefault();
                void connectMount();
              }}
            >
              <div className="space-y-1.5">
                <Label htmlFor="peer-pairing-code">{t(($) => $.rail.peer.pairing_code_label)}</Label>
                <Input
                  id="peer-pairing-code"
                  value={pairingCode}
                  onChange={(event) => setPairingCode(event.target.value)}
                  placeholder={t(($) => $.rail.peer.pairing_code_placeholder)}
                  autoComplete="off"
                  required
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="peer-local-slug">{t(($) => $.rail.peer.local_slug_label)}</Label>
                <Input
                  id="peer-local-slug"
                  value={localSlug}
                  onChange={(event) => setLocalSlug(event.target.value)}
                  placeholder={t(($) => $.rail.peer.local_slug_placeholder)}
                  autoComplete="off"
                />
              </div>
              <label className="flex cursor-pointer items-start gap-2 text-body">
                <Checkbox
                  checked={allowAgentRead}
                  onCheckedChange={(checked) => setAllowAgentRead(checked === true)}
                  className="mt-0.5"
                />
                <span>
                  <span className="block">{t(($) => $.rail.peer.allow_agent_read_label)}</span>
                  <span className="mt-0.5 block text-caption text-muted-foreground">
                    {t(($) => $.rail.peer.allow_agent_read_description)}
                  </span>
                </span>
              </label>
              <Button type="submit" className="w-full" disabled={!pairingCode.trim() || busy} aria-busy={connect.isPending}>
                {connect.isPending ? <Loader2 className="animate-spin motion-reduce:animate-none" /> : <Network />}
                {connect.isPending ? t(($) => $.rail.peer.connecting) : t(($) => $.rail.peer.connect)}
              </Button>
            </form>
          </TabsContent>
          <TabsContent value="connected" className="pt-2">
            {mountsQuery.isPending ? (
              <p role="status" className="py-6 text-center text-body text-muted-foreground">
                {t(($) => $.rail.peer.loading)}
              </p>
            ) : mountsQuery.isError ? (
              <div className="py-4 text-center">
                <p className="text-body text-muted-foreground">{t(($) => $.rail.peer.load_failed)}</p>
                <Button variant="outline" size="sm" className="mt-3" onClick={() => void mountsQuery.refetch()}>
                  {t(($) => $.rail.peer.retry)}
                </Button>
              </div>
            ) : mounts.length === 0 ? (
              <p className="py-6 text-center text-body text-muted-foreground">
                {t(($) => $.rail.peer.connected_empty)}
              </p>
            ) : (
              <div className="max-h-80 space-y-3 overflow-y-auto">
                {mounts.map((mount) => (
                  <div key={mount.id} className="rounded-lg border border-surface-border p-3">
                    <div className="flex items-start justify-between gap-3">
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate text-body font-medium">{mount.remote_workspace_name}</span>
                          <Badge variant="secondary">{t(($) => $.rail.peer.badge)}</Badge>
                          <Badge variant={mount.status === "connected" ? "outline" : "destructive"}>
                            {t(($) => $.rail.peer.status[mount.status])}
                          </Badge>
                        </div>
                        <div className="mt-1 truncate text-caption text-muted-foreground" title={mount.remote_server_url}>
                          {mount.remote_server_url}
                        </div>
                        <div className="mt-1 text-caption text-muted-foreground">
                          {t(($) => $.rail.peer.role[mount.role])}
                          {" · "}
                          {t(($) => $.rail.peer.access[mount.access_mode])}
                        </div>
                        {mount.last_error ? (
                          <div className="mt-1 text-caption text-destructive">{mount.last_error}</div>
                        ) : null}
                      </div>
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={busy}
                        onClick={() => void disconnectMount(mount)}
                      >
                        <Unplug />
                        {t(($) => $.rail.peer.disconnect)}
                      </Button>
                    </div>
                    <div className="mt-3 flex items-center justify-between gap-3 border-t border-surface-border pt-3">
                      <Label htmlFor={`peer-agent-read-${mount.id}`} className="text-caption font-normal">
                        {t(($) => $.rail.peer.agent_read_toggle)}
                      </Label>
                      <Switch
                        id={`peer-agent-read-${mount.id}`}
                        size="sm"
                        checked={mount.allow_agent_read}
                        disabled={update.isPending}
                        onCheckedChange={(checked) => updateAgentRead(mount, checked)}
                        aria-label={t(($) => $.rail.peer.agent_read_toggle_for, { name: mount.remote_workspace_name })}
                      />
                    </div>
                  </div>
                ))}
              </div>
            )}
          </TabsContent>
        </Tabs>
      </DialogContent>
    </Dialog>
  );
}

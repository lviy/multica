"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Copy, Loader2, Plus, X } from "@multica/ui/icons";
import { toast } from "sonner";
import { copyText } from "@multica/ui/lib/clipboard";
import type { PeerAccessMode, PeerInvite, PeerInviteRole } from "@multica/core/types";
import { peerGrantListOptions, peerInviteListOptions } from "@multica/core/workspace/queries";
import {
  useCreatePeerInvite,
  useRevokePeerGrant,
  useRevokePeerInvite,
} from "@multica/core/workspace/mutations";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { IconButton } from "@multica/ui/components/common/icon-button";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { useLocale, useT } from "../../i18n";
import { SettingsCard, SettingsSection } from "./settings-layout";

export function PeerSharingSection({ workspaceId }: { workspaceId: string }) {
  const { t } = useT("settings");
  const locale = useLocale();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState<PeerInviteRole>("member");
  const [accessMode, setAccessMode] = useState<PeerAccessMode>("read_write");
  const [createdInvite, setCreatedInvite] = useState<PeerInvite | null>(null);
  const invitesQuery = useQuery(peerInviteListOptions(workspaceId));
  const grantsQuery = useQuery(peerGrantListOptions(workspaceId));
  const createInvite = useCreatePeerInvite(workspaceId);
  const revokeInvite = useRevokePeerInvite(workspaceId);
  const revokeGrant = useRevokePeerGrant(workspaceId);
  const invites = invitesQuery.data ?? [];
  const grants = (grantsQuery.data ?? []).filter((grant) => !grant.revoked_at);

  const generateInvite = async () => {
    if (!email.trim()) return;
    try {
      const invite = await createInvite.mutateAsync({
        invitee_email: email.trim(),
        role,
        access_mode: accessMode,
      });
      setCreatedInvite(invite);
      setEmail("");
      toast.success(t(($) => $.members.peer.create_success));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t(($) => $.members.peer.create_failed));
    }
  };

  const copyPairingCode = async () => {
    if (!createdInvite?.pairing_code) return;
    if (await copyText(createdInvite.pairing_code)) {
      toast.success(t(($) => $.members.peer.copied));
    } else {
      toast.error(t(($) => $.members.peer.copy_failed));
    }
  };

  return (
    <SettingsSection
      title={t(($) => $.members.peer.title)}
      description={t(($) => $.members.peer.description)}
    >
      <div className="space-y-4 rounded-lg border border-surface-border p-4">
        <form
          className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_9rem_11rem_auto] sm:items-end"
          onSubmit={(event) => {
            event.preventDefault();
            void generateInvite();
          }}
        >
          <div className="space-y-1.5">
            <Label htmlFor="peer-invite-email">{t(($) => $.members.peer.email_label)}</Label>
            <Input
              id="peer-invite-email"
              type="email"
              value={email}
              onChange={(event) => setEmail(event.target.value)}
              placeholder={t(($) => $.members.peer.email_placeholder)}
              autoComplete="off"
              required
            />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="peer-invite-role">{t(($) => $.members.peer.role_label)}</Label>
            <select
              id="peer-invite-role"
              className="h-9 w-full rounded-md border bg-background px-3 text-body"
              value={role}
              onChange={(event) => setRole(event.target.value as PeerInviteRole)}
            >
              <option value="member">{t(($) => $.members.peer.role.member)}</option>
              <option value="guest">{t(($) => $.members.peer.role.guest)}</option>
            </select>
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="peer-access-mode">{t(($) => $.members.peer.access_label)}</Label>
            <select
              id="peer-access-mode"
              className="h-9 w-full rounded-md border bg-background px-3 text-body"
              value={accessMode}
              onChange={(event) => setAccessMode(event.target.value as PeerAccessMode)}
            >
              <option value="read_write">{t(($) => $.members.peer.access.read_write)}</option>
              <option value="read_only">{t(($) => $.members.peer.access.read_only)}</option>
            </select>
          </div>
          <Button type="submit" disabled={!email.trim() || createInvite.isPending} aria-busy={createInvite.isPending}>
            {createInvite.isPending ? <Loader2 className="animate-spin motion-reduce:animate-none" /> : <Plus />}
            {createInvite.isPending ? t(($) => $.members.peer.generating) : t(($) => $.members.peer.generate)}
          </Button>
        </form>

        {createdInvite?.pairing_code ? (
          <div className="rounded-lg border border-brand/30 bg-brand/5 p-3">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <div className="text-body font-medium">{t(($) => $.members.peer.pairing_code_title)}</div>
                <p className="mt-1 text-caption text-muted-foreground">
                  {t(($) => $.members.peer.pairing_code_description)}
                </p>
              </div>
              <Button variant="outline" size="sm" onClick={() => void copyPairingCode()}>
                <Copy />
                {t(($) => $.members.peer.copy)}
              </Button>
            </div>
            <code className="mt-3 block break-all rounded-md bg-background px-3 py-2 text-caption">
              {createdInvite.pairing_code}
            </code>
          </div>
        ) : null}
      </div>

      <SettingsSection title={t(($) => $.members.peer.invites_title)}>
        {invitesQuery.isError ? (
          <p role="alert" className="text-body text-muted-foreground">{t(($) => $.members.peer.load_failed)}</p>
        ) : invites.length === 0 ? (
          <p className="text-body text-muted-foreground">{t(($) => $.members.peer.empty_invites)}</p>
        ) : (
          <SettingsCard>
            {invites.map((invite) => {
              const status = invite.status ?? "pending";
              return (
                <div key={invite.id} className="flex items-center gap-3 px-4 py-3">
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-body font-medium">{invite.invitee_email}</div>
                    <div className="mt-0.5 text-caption text-muted-foreground">
                      {t(($) => $.members.peer.role[invite.role])}
                      {" · "}
                      {t(($) => $.members.peer.access[invite.access_mode])}
                      {" · "}
                      {t(($) => $.members.peer.expires, {
                        date: new Date(invite.expires_at).toLocaleString(locale),
                      })}
                    </div>
                  </div>
                  <Badge variant={status === "pending" ? "secondary" : "outline"}>
                    {t(($) => $.members.peer.status[status])}
                  </Badge>
                  {status === "pending" ? (
                    <IconButton
                      variant="ghost"
                      size="icon-sm"
                      disabled={revokeInvite.isPending}
                      label={t(($) => $.members.peer.revoke_invite_for, { email: invite.invitee_email })}
                      onClick={() => {
                        void revokeInvite
                          .mutateAsync(invite.id)
                          .catch((error) => {
                            toast.error(error instanceof Error ? error.message : t(($) => $.members.peer.revoke_failed));
                          });
                      }}
                    >
                      <X className="size-4 text-muted-foreground" />
                    </IconButton>
                  ) : null}
                </div>
              );
            })}
          </SettingsCard>
        )}
      </SettingsSection>

      <SettingsSection title={t(($) => $.members.peer.grants_title)}>
        {grantsQuery.isError ? (
          <p role="alert" className="text-body text-muted-foreground">{t(($) => $.members.peer.load_failed)}</p>
        ) : grants.length === 0 ? (
          <p className="text-body text-muted-foreground">{t(($) => $.members.peer.empty_grants)}</p>
        ) : (
          <SettingsCard>
            {grants.map((grant) => (
              <div key={grant.id} className="flex items-center gap-3 px-4 py-3">
                <div className="min-w-0 flex-1">
                  <div className="truncate text-body font-medium">{grant.invitee_email}</div>
                  <div className="mt-0.5 truncate text-caption text-muted-foreground">
                    {grant.peer_instance_name}
                    {" · "}
                    {t(($) => $.members.peer.access[grant.access_mode])}
                    {" · "}
                    {grant.last_used_at
                      ? t(($) => $.members.peer.last_used, {
                          date: new Date(grant.last_used_at).toLocaleString(locale),
                        })
                      : t(($) => $.members.peer.never_used)}
                  </div>
                </div>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={revokeGrant.isPending}
                  onClick={() => {
                    void revokeGrant
                      .mutateAsync(grant.id)
                      .catch((error) => {
                        toast.error(error instanceof Error ? error.message : t(($) => $.members.peer.revoke_failed));
                      });
                  }}
                >
                  <X />
                  {t(($) => $.members.peer.revoke)}
                </Button>
              </div>
            ))}
          </SettingsCard>
        )}
      </SettingsSection>
    </SettingsSection>
  );
}

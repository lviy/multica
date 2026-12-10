"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";
import {
  ArrowUpRight,
  ChevronDown,
  ChevronRight,
  Code,
  Table2,
  X,
} from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import { CopyCheckIcon } from "@multica/ui/components/common/copy-check-icon";
import { copyText } from "@multica/ui/lib/clipboard";
import { cn } from "@multica/ui/lib/utils";
import type { Attachment } from "@multica/core/types";
import type { PinnedItem } from "@multica/core/pinned-panel";
import {
  orderStandaloneAttachments,
  selectStandaloneAttachments,
  standaloneAttachmentGroup,
} from "@multica/core/attachments/image-sequence";
import { Attachment as AttachmentRenderer, AttachmentDownloadProvider } from "../editor";
import { RichContent } from "../rich-content";
import { useOptionalNavigation } from "../navigation";
import { useT } from "../i18n";

interface PinnedPanelCardProps {
  item: PinnedItem;
  singleItem: boolean;
  isHighlighted: boolean;
  highlightSeq: number;
  onToggleCollapse: () => void;
  onUnpin: () => void;
}

function summarizeCollapsedMarkdown(content: string): string {
  const cleaned = content
    .replace(/```[^\n]*\n?/g, " ")
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/[*_`~>|]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
  return cleaned.length > 140 ? `${cleaned.slice(0, 140)}...` : cleaned;
}

function PinnedCardAttachments({
  attachments,
  content,
}: {
  attachments?: Attachment[];
  content: string;
}) {
  const standalone = useMemo(() => {
    if (!attachments?.length) return [];
    return orderStandaloneAttachments(selectStandaloneAttachments(content, attachments));
  }, [attachments, content]);

  if (!attachments?.length || standalone.length === 0) return null;

  const images = standalone.filter((a) => standaloneAttachmentGroup(a) === "image");
  const files = standalone.filter((a) => standaloneAttachmentGroup(a) === "file");

  return (
    <AttachmentDownloadProvider attachments={attachments}>
      <div className="mt-2 flex flex-col gap-2">
        {images.length > 0 && (
          <div className="flex flex-col items-start gap-2">
            {images.map((attachment) => (
              <AttachmentRenderer
                key={attachment.id}
                attachment={{ kind: "record", attachment }}
                layout="card"
              />
            ))}
          </div>
        )}
        {files.length > 0 && (
          <div className="flex flex-wrap gap-2">
            {files.map((attachment) => (
              <AttachmentRenderer
                key={attachment.id}
                attachment={{ kind: "record", attachment }}
                layout="card"
              />
            ))}
          </div>
        )}
      </div>
    </AttachmentDownloadProvider>
  );
}

export function PinnedPanelCard({
  item,
  singleItem,
  isHighlighted,
  highlightSeq,
  onToggleCollapse,
  onUnpin,
}: PinnedPanelCardProps) {
  const { t } = useT("layout");
  const navigation = useOptionalNavigation();
  const cardRef = useRef<HTMLElement>(null);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!isHighlighted) return;
    cardRef.current?.scrollIntoView?.({ block: "nearest", behavior: "smooth" });
  }, [isHighlighted, highlightSeq]);

  const kindBadge = useMemo(() => {
    if (item.sourceKind === "selection") {
      return { label: t(($) => $.pinned_panel.kind_selection), icon: null };
    }
    if (item.sourceKind === "block") {
      if (item.blockKind === "table") {
        return {
          label: t(($) => $.pinned_panel.kind_table),
          icon: <Table2 className="size-3 shrink-0" />,
        };
      }
      return {
        label: t(($) => $.pinned_panel.kind_code),
        icon: <Code className="size-3 shrink-0" />,
      };
    }
    return null;
  }, [item.blockKind, item.sourceKind, t]);

  const fallbackSourceLabel =
    item.sourceKind === "issue-comment"
      ? t(($) => $.pinned_panel.kind_comment)
      : t(($) => $.pinned_panel.kind_chat);

  const primaryTitle = item.authorName || item.sourceLabel || fallbackSourceLabel;
  const secondarySubtitle =
    item.authorName && item.sourceLabel ? item.sourceLabel : undefined;

  const handleCopy = async () => {
    const ok = await copyText(item.content);
    if (ok) {
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } else {
      toast.error(t(($) => $.pinned_panel.copy_failed));
    }
  };

  const handleJumpToSource = () => {
    if (!item.sourceRoute) return;
    navigation?.push(item.sourceRoute);
    const hashIndex = item.sourceRoute.indexOf("#");
    if (hashIndex >= 0 && typeof document !== "undefined") {
      const targetId = item.sourceRoute.slice(hashIndex + 1);
      if (targetId) {
        const el = document.getElementById(targetId);
        el?.scrollIntoView?.({ block: "center", behavior: "smooth" });
      }
    }
  };

  const collapsedSummary = useMemo(
    () => (item.collapsed ? summarizeCollapsedMarkdown(item.content) : ""),
    [item.collapsed, item.content],
  );

  return (
    <article
      ref={cardRef}
      data-slot="pinned-panel-card"
      data-testid={`pinned-panel-card-${item.id}`}
      data-collapsed={item.collapsed ? "true" : "false"}
      data-highlighted={isHighlighted ? "true" : "false"}
      className={cn(
        "flex flex-col rounded-lg border border-border bg-card transition-[background-color,box-shadow,border-color] duration-300",
        singleItem && !item.collapsed && "min-h-full",
        isHighlighted &&
          "border-brand/50 bg-[color-mix(in_srgb,var(--card)_94%,var(--brand)_6%)] ring-2 ring-brand/30",
      )}
    >
      {/* Card Header */}
      <div className="flex shrink-0 items-center justify-between gap-1.5 border-b border-border/60 px-2 py-1.5">
        <button
          type="button"
          onClick={onToggleCollapse}
          aria-expanded={!item.collapsed}
          aria-label={
            item.collapsed
              ? t(($) => $.pinned_panel.expand_item)
              : t(($) => $.pinned_panel.collapse_item)
          }
          className="flex min-w-0 flex-1 items-center gap-1.5 rounded-sm text-left hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/70"
        >
          {item.collapsed ? (
            <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />
          ) : (
            <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
          )}
          <span className="truncate text-caption font-medium text-foreground" title={primaryTitle}>
            {primaryTitle}
          </span>
          {secondarySubtitle && (
            <span
              className="truncate text-caption text-muted-foreground"
              title={secondarySubtitle}
            >
              · {secondarySubtitle}
            </span>
          )}
          {kindBadge && (
            <span className="inline-flex shrink-0 items-center gap-1 rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium leading-none text-muted-foreground">
              {kindBadge.icon}
              {kindBadge.label}
            </span>
          )}
        </button>

        <div className="flex shrink-0 items-center gap-0.5">
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  className="text-muted-foreground"
                  aria-label={
                    copied ? t(($) => $.pinned_panel.copied) : t(($) => $.pinned_panel.copy)
                  }
                  onClick={() => void handleCopy()}
                />
              }
            >
              <CopyCheckIcon copied={copied} />
            </TooltipTrigger>
            <TooltipContent side="bottom">
              {copied ? t(($) => $.pinned_panel.copied) : t(($) => $.pinned_panel.copy)}
            </TooltipContent>
          </Tooltip>

          {item.sourceRoute && (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-xs"
                    className="text-muted-foreground"
                    aria-label={t(($) => $.pinned_panel.jump_to_source)}
                    onClick={handleJumpToSource}
                  />
                }
              >
                <ArrowUpRight className="size-3.5" />
              </TooltipTrigger>
              <TooltipContent side="bottom">
                {t(($) => $.pinned_panel.jump_to_source)}
              </TooltipContent>
            </Tooltip>
          )}

          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  className="text-muted-foreground hover:text-foreground"
                  aria-label={t(($) => $.pinned_panel.unpin)}
                  onClick={onUnpin}
                />
              }
            >
              <X className="size-3.5" />
            </TooltipTrigger>
            <TooltipContent side="bottom">
              {t(($) => $.pinned_panel.unpin)}
            </TooltipContent>
          </Tooltip>
        </div>
      </div>

      {/* Card Body or Collapsed Preview */}
      {item.collapsed ? (
        collapsedSummary ? (
          <button
            type="button"
            onClick={onToggleCollapse}
            className="truncate px-3 py-1.5 text-left text-caption text-muted-foreground hover:text-foreground"
          >
            {collapsedSummary}
          </button>
        ) : null
      ) : (
        <div className="min-w-0 flex-1 overflow-x-auto px-3 py-2.5">
          {item.content.trim().length > 0 && (
            <RichContent
              content={item.content}
              attachments={item.attachments}
              density="compact"
              phase="settled"
            />
          )}
          <PinnedCardAttachments attachments={item.attachments} content={item.content} />
        </div>
      )}
    </article>
  );
}

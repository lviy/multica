package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// Peer commands expose only the server's read-only cross-instance context
// gateway. Remote credentials stay on the server; this CLI uses the caller's
// ordinary local token (including a task-scoped mat_ token via newAPIClient).
var peerCmd = &cobra.Command{
	Use:   "peer",
	Short: "Read context from connected remote Labs",
}

var peerListCmd = &cobra.Command{
	Use:   "list",
	Short: "List remote Labs available for Agent read-only context",
	RunE:  runPeerList,
}

var peerContextCmd = &cobra.Command{
	Use:   "context <slug>",
	Short: "Get a remote Lab and its workspace context",
	Args:  exactArgs(1),
	RunE:  runPeerContext,
}

var peerIssueCmd = &cobra.Command{
	Use:   "issue",
	Short: "Read issues in a remote Lab",
}

var peerIssueListCmd = &cobra.Command{
	Use:   "list",
	Short: "List issues in a remote Lab",
	RunE:  runPeerIssueList,
}

var peerIssueGetCmd = &cobra.Command{
	Use:   "get <id-or-key>",
	Short: "Get an issue from a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerIssueGet,
}

var peerIssueSearchCmd = &cobra.Command{
	Use:   "search <query>",
	Short: "Search issues in a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerIssueSearch,
}

var peerCommentCmd = &cobra.Command{
	Use:   "comment",
	Short: "Read issue comments in a remote Lab",
}

var peerCommentListCmd = &cobra.Command{
	Use:   "list <issue-id-or-key>",
	Short: "List comments on an issue in a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerCommentList,
}

var peerProjectCmd = &cobra.Command{
	Use:   "project",
	Short: "Read projects in a remote Lab",
}

var peerProjectListCmd = &cobra.Command{
	Use:   "list",
	Short: "List projects in a remote Lab",
	RunE:  runPeerProjectList,
}

var peerProjectGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Get a project from a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerProjectGet,
}

var peerDocCmd = &cobra.Command{
	Use:   "doc",
	Short: "Read docs in a remote Lab",
}

var peerDocListCmd = &cobra.Command{
	Use:   "list",
	Short: "List docs and folders in a remote Lab",
	RunE:  runPeerDocList,
}

var peerDocGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Get a doc from a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerDocGet,
}

var peerDocSearchCmd = &cobra.Command{
	Use:   "search <query>",
	Short: "Search docs in a remote Lab",
	Args:  exactArgs(1),
	RunE:  runPeerDocSearch,
}

func init() {
	peerCmd.AddCommand(peerListCmd, peerContextCmd, peerIssueCmd, peerCommentCmd, peerProjectCmd, peerDocCmd)
	peerIssueCmd.AddCommand(peerIssueListCmd, peerIssueGetCmd, peerIssueSearchCmd)
	peerCommentCmd.AddCommand(peerCommentListCmd)
	peerProjectCmd.AddCommand(peerProjectListCmd, peerProjectGetCmd)
	peerDocCmd.AddCommand(peerDocListCmd, peerDocGetCmd, peerDocSearchCmd)

	for _, cmd := range []*cobra.Command{
		peerIssueListCmd, peerIssueGetCmd, peerIssueSearchCmd, peerCommentListCmd,
		peerProjectListCmd, peerProjectGetCmd, peerDocListCmd, peerDocGetCmd, peerDocSearchCmd,
	} {
		cmd.Flags().String("peer", "", "Remote Lab slug (required)")
	}

	peerListCmd.Flags().String("output", "table", "Output format: table or json")
	peerContextCmd.Flags().String("output", "json", "Output format: json")
	peerIssueListCmd.Flags().String("status", "", "Filter by status")
	peerIssueListCmd.Flags().Int("limit", 50, "Maximum number of issues to return (1-100)")
	peerIssueListCmd.Flags().String("output", "table", "Output format: table or json")
	peerIssueGetCmd.Flags().String("output", "json", "Output format: json")
	peerIssueSearchCmd.Flags().Int("limit", 20, "Maximum number of results to return")
	peerIssueSearchCmd.Flags().String("output", "table", "Output format: table or json")
	peerCommentListCmd.Flags().Bool("roots-only", false, "Only return top-level comments")
	peerCommentListCmd.Flags().Bool("summary", false, "Clip each comment to a short preview")
	peerCommentListCmd.Flags().String("thread", "", "Return the thread containing this comment ID")
	peerCommentListCmd.Flags().Int("tail", 0, "With --thread, cap replies to the N most recent (0 returns only the root)")
	peerCommentListCmd.Flags().Bool("compact", false, "Drop empty and redundant fields from JSON output")
	peerCommentListCmd.Flags().String("output", "json", "Output format: json")
	peerProjectListCmd.Flags().String("output", "table", "Output format: table or json")
	peerProjectGetCmd.Flags().String("output", "json", "Output format: json")
	peerDocListCmd.Flags().String("output", "table", "Output format: table or json")
	peerDocGetCmd.Flags().String("output", "json", "Output format: json")
	peerDocSearchCmd.Flags().String("output", "table", "Output format: table or json")
}

func peerAPIClient(cmd *cobra.Command) (*cli.APIClient, string, error) {
	slug, _ := cmd.Flags().GetString("peer")
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, "", fmt.Errorf("--peer is required")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return nil, "", err
	}
	return client, slug, nil
}

func peerContextPath(slug, suffix string) string {
	path := "/api/peer/context/" + url.PathEscape(slug)
	if suffix != "" {
		path += "/" + suffix
	}
	return path
}

func peerJSONOnly(cmd *cobra.Command, value any) error {
	output, _ := cmd.Flags().GetString("output")
	if output != "json" {
		return fmt.Errorf("invalid --output %q; valid value: json", output)
	}
	return cli.PrintJSON(os.Stdout, value)
}

func peerTableOrJSON(cmd *cobra.Command, value any, headers []string, rows [][]string) error {
	output, _ := cmd.Flags().GetString("output")
	switch output {
	case "json":
		return cli.PrintJSON(os.Stdout, value)
	case "table":
		cli.PrintTable(os.Stdout, headers, rows)
		return nil
	default:
		return fmt.Errorf("invalid --output %q; valid values: table, json", output)
	}
}

func peerObjects(value any) []map[string]any {
	raw, _ := value.([]any)
	items := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		if item, ok := entry.(map[string]any); ok {
			items = append(items, item)
		}
	}
	return items
}

func runPeerList(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var workspaces []map[string]any
	if err := client.GetJSON(ctx, "/api/peer/context/workspaces", &workspaces); err != nil {
		return fmt.Errorf("list peer workspaces: %w", err)
	}
	rows := make([][]string, 0, len(workspaces))
	for _, workspace := range workspaces {
		rows = append(rows, []string{
			strVal(workspace, "slug"), strVal(workspace, "name"),
			strVal(workspace, "origin"), strVal(workspace, "role"),
		})
	}
	return peerTableOrJSON(cmd, workspaces, []string{"SLUG", "NAME", "ORIGIN", "ROLE"}, rows)
}

func runPeerContext(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var workspace map[string]any
	path := peerContextPath(args[0], "workspace")
	if err := client.GetJSON(ctx, path, &workspace); err != nil {
		return fmt.Errorf("get peer workspace: %w", err)
	}
	return peerJSONOnly(cmd, workspace)
}

func runPeerIssueList(cmd *cobra.Command, _ []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 || limit > issueListMaxPageSize {
		return fmt.Errorf("--limit must be between 1 and %d", issueListMaxPageSize)
	}
	params := url.Values{}
	params.Set("limit", strconv.Itoa(limit))
	if status, _ := cmd.Flags().GetString("status"); status != "" {
		params.Set("status", status)
	}

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result map[string]any
	if err := client.GetJSON(ctx, peerContextPath(slug, "issues?"+params.Encode()), &result); err != nil {
		return fmt.Errorf("list peer issues: %w", err)
	}
	issues := peerObjects(result["issues"])
	rows := make([][]string, 0, len(issues))
	for _, issue := range issues {
		rows = append(rows, []string{
			issueDisplayKey(issue), strVal(issue, "title"), strVal(issue, "status"),
			strVal(issue, "priority"), dayOf(strVal(issue, "updated_at")),
		})
	}
	return peerTableOrJSON(cmd, result, []string{"KEY", "TITLE", "STATUS", "PRIORITY", "UPDATED"}, rows)
}

func runPeerIssueGet(cmd *cobra.Command, args []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var issue map[string]any
	path := peerContextPath(slug, "issues/"+url.PathEscape(args[0]))
	if err := client.GetJSON(ctx, path, &issue); err != nil {
		return fmt.Errorf("get peer issue: %w", err)
	}
	return peerJSONOnly(cmd, issue)
}

func runPeerIssueSearch(cmd *cobra.Command, args []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 {
		return fmt.Errorf("--limit must be a positive integer")
	}
	params := url.Values{}
	params.Set("q", args[0])
	params.Set("limit", strconv.Itoa(limit))

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result map[string]any
	if err := client.GetJSON(ctx, peerContextPath(slug, "issues/search?"+params.Encode()), &result); err != nil {
		return fmt.Errorf("search peer issues: %w", err)
	}
	issues := peerObjects(result["issues"])
	rows := make([][]string, 0, len(issues))
	for _, issue := range issues {
		match := strVal(issue, "match_source")
		if snippet := strVal(issue, "matched_snippet"); snippet != "" {
			if utf8.RuneCountInString(snippet) > 50 {
				snippet = string([]rune(snippet)[:47]) + "..."
			}
			match += ": " + snippet
		}
		rows = append(rows, []string{
			issueDisplayKey(issue), strVal(issue, "title"), strVal(issue, "status"), match,
		})
	}
	return peerTableOrJSON(cmd, result, []string{"KEY", "TITLE", "STATUS", "MATCH"}, rows)
}

func runPeerCommentList(cmd *cobra.Command, args []string) error {
	thread, _ := cmd.Flags().GetString("thread")
	tail, _ := cmd.Flags().GetInt("tail")
	tailSet := cmd.Flags().Changed("tail")
	rootsOnly, _ := cmd.Flags().GetBool("roots-only")
	if tailSet && tail < 0 {
		return fmt.Errorf("--tail must be a non-negative integer")
	}
	if tailSet && thread == "" {
		return fmt.Errorf("--tail requires --thread")
	}
	if rootsOnly && thread != "" {
		return fmt.Errorf("--roots-only and --thread are mutually exclusive")
	}
	if rootsOnly && tailSet {
		return fmt.Errorf("--roots-only and --tail are mutually exclusive")
	}
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}

	params := url.Values{}
	if rootsOnly {
		params.Set("roots_only", "true")
	}
	if summary, _ := cmd.Flags().GetBool("summary"); summary {
		params.Set("summary", "true")
	}
	if thread != "" {
		params.Set("thread", thread)
	}
	if tailSet {
		params.Set("tail", strconv.Itoa(tail))
	}
	if !rootsOnly && !tailSet {
		params.Set("fold", "true")
	}

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var comments []map[string]any
	path := peerContextPath(slug, "issues/"+url.PathEscape(args[0])+"/comments?"+params.Encode())
	if err := client.GetJSON(ctx, path, &comments); err != nil {
		return fmt.Errorf("list peer comments: %w", err)
	}
	if compact, _ := cmd.Flags().GetBool("compact"); compact {
		compactComments(comments)
	}
	return peerJSONOnly(cmd, comments)
}

func runPeerProjectList(cmd *cobra.Command, _ []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.GetJSON(ctx, peerContextPath(slug, "projects"), &result); err != nil {
		return fmt.Errorf("list peer projects: %w", err)
	}
	projects := peerObjects(result["projects"])
	rows := make([][]string, 0, len(projects))
	for _, project := range projects {
		rows = append(rows, []string{
			strVal(project, "id"), strVal(project, "title"), strVal(project, "status"),
			strVal(project, "priority"), dayOf(strVal(project, "updated_at")),
		})
	}
	return peerTableOrJSON(cmd, result, []string{"ID", "TITLE", "STATUS", "PRIORITY", "UPDATED"}, rows)
}

func runPeerProjectGet(cmd *cobra.Command, args []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var project map[string]any
	path := peerContextPath(slug, "projects/"+url.PathEscape(args[0]))
	if err := client.GetJSON(ctx, path, &project); err != nil {
		return fmt.Errorf("get peer project: %w", err)
	}
	return peerJSONOnly(cmd, project)
}

func runPeerDocList(cmd *cobra.Command, _ []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var tree docTree
	if err := client.GetJSON(ctx, peerContextPath(slug, "docs"), &tree); err != nil {
		return fmt.Errorf("list peer docs: %w", err)
	}
	paths := docFolderPaths(tree.Folders)
	rows := make([][]string, 0, len(tree.Folders)+len(tree.Docs))
	for _, folder := range tree.Folders {
		rows = append(rows, []string{strVal(folder, "id"), "folder", paths[strVal(folder, "id")] + "/", "", ""})
	}
	for _, doc := range tree.Docs {
		path := strVal(doc, "title")
		if folder := paths[strVal(doc, "folder_id")]; folder != "" {
			path = folder + "/" + path
		}
		rows = append(rows, []string{
			strVal(doc, "id"), "doc", path, strVal(doc, "revision"), dayOf(strVal(doc, "updated_at")),
		})
	}
	return peerTableOrJSON(cmd, tree, []string{"ID", "TYPE", "PATH", "REVISION", "UPDATED"}, rows)
}

func runPeerDocGet(cmd *cobra.Command, args []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var doc map[string]any
	path := peerContextPath(slug, "docs/"+url.PathEscape(args[0]))
	if err := client.GetJSON(ctx, path, &doc); err != nil {
		return fmt.Errorf("get peer doc: %w", err)
	}
	return peerJSONOnly(cmd, doc)
}

func runPeerDocSearch(cmd *cobra.Command, args []string) error {
	client, slug, err := peerAPIClient(cmd)
	if err != nil {
		return err
	}
	params := url.Values{}
	params.Set("q", args[0])
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.GetJSON(ctx, peerContextPath(slug, "docs/search?"+params.Encode()), &result); err != nil {
		return fmt.Errorf("search peer docs: %w", err)
	}
	docs := peerObjects(result["docs"])
	rows := make([][]string, 0, len(docs))
	for _, doc := range docs {
		match := strVal(doc, "match_source")
		if snippet := strVal(doc, "matched_snippet"); snippet != "" {
			if utf8.RuneCountInString(snippet) > 60 {
				snippet = string([]rune(snippet)[:57]) + "..."
			}
			match += ": " + snippet
		}
		rows = append(rows, []string{
			strVal(doc, "id"), strVal(doc, "title"), dayOf(strVal(doc, "updated_at")), match,
		})
	}
	return peerTableOrJSON(cmd, result, []string{"ID", "TITLE", "UPDATED", "MATCH"}, rows)
}

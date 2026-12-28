package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func newPeerTestCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "peer-test"}
	cmd.Flags().String("peer", "", "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().String("status", "", "")
	cmd.Flags().Int("limit", 50, "")
	cmd.Flags().String("thread", "", "")
	cmd.Flags().Int("tail", 0, "")
	cmd.Flags().Bool("roots-only", false, "")
	cmd.Flags().Bool("summary", false, "")
	cmd.Flags().Bool("compact", false, "")
	return cmd
}

func runPeerTestCommand(cmd *cobra.Command, command string, args []string) error {
	switch command {
	case "list":
		return runPeerList(cmd, args)
	case "context":
		return runPeerContext(cmd, args)
	case "issue list":
		return runPeerIssueList(cmd, args)
	case "issue get":
		return runPeerIssueGet(cmd, args)
	case "issue search":
		return runPeerIssueSearch(cmd, args)
	case "comment list":
		return runPeerCommentList(cmd, args)
	case "project list":
		return runPeerProjectList(cmd, args)
	case "project get":
		return runPeerProjectGet(cmd, args)
	case "doc list":
		return runPeerDocList(cmd, args)
	case "doc get":
		return runPeerDocGet(cmd, args)
	case "doc search":
		return runPeerDocSearch(cmd, args)
	default:
		panic("unknown peer test command: " + command)
	}
}

func TestPeerCommandsUseReadOnlyGateway(t *testing.T) {
	tests := []struct {
		name       string
		command    string
		args       []string
		flags      map[string]string
		wantURI    string
		body       string
		wantOutput string
	}{
		{
			name: "workspace list table", command: "list",
			flags:      map[string]string{"output": "table"},
			wantURI:    "/api/peer/context/workspaces",
			body:       `[{"slug":"remote-lab","name":"Remote Lab","origin":"https://host.example","role":"member"}]`,
			wantOutput: "remote-lab",
		},
		{
			name: "workspace context", command: "context", args: []string{"remote-lab"},
			wantURI: "/api/peer/context/remote-lab/workspace",
			body:    `{"id":"remote-workspace","context":"shared context"}`, wantOutput: "shared context",
		},
		{
			name: "issue list", command: "issue list",
			flags:      map[string]string{"peer": "remote-lab", "status": "in_review", "limit": "7"},
			wantURI:    "/api/peer/context/remote-lab/issues?limit=7&status=in_review",
			body:       `{"issues":[{"id":"issue-1","identifier":"REM-1","title":"Remote issue","status":"in_review"}],"total":1}`,
			wantOutput: "REM-1",
		},
		{
			name: "issue get by key", command: "issue get", args: []string{"REM-1"},
			flags:   map[string]string{"peer": "remote-lab"},
			wantURI: "/api/peer/context/remote-lab/issues/REM-1",
			body:    `{"id":"issue-1","identifier":"REM-1","title":"Remote issue"}`, wantOutput: "REM-1",
		},
		{
			name: "issue search table", command: "issue search", args: []string{"hello world"},
			flags:      map[string]string{"peer": "remote-lab", "limit": "3", "output": "table"},
			wantURI:    "/api/peer/context/remote-lab/issues/search?limit=3&q=hello+world",
			body:       `{"issues":[{"identifier":"REM-2","title":"Hello","status":"todo","match_source":"title"}]}`,
			wantOutput: "REM-2",
		},
		{
			name: "comment list compact", command: "comment list", args: []string{"REM-1"},
			flags:      map[string]string{"peer": "remote-lab", "roots-only": "true", "summary": "true", "compact": "true"},
			wantURI:    "/api/peer/context/remote-lab/issues/REM-1/comments?roots_only=true&summary=true",
			body:       `[{"id":"comment-1","issue_id":"issue-1","content":"summary","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","last_used_at":null,"attachments":[]}]`,
			wantOutput: "comment-1",
		},
		{
			name: "project list", command: "project list",
			flags:   map[string]string{"peer": "remote-lab"},
			wantURI: "/api/peer/context/remote-lab/projects",
			body:    `{"projects":[{"id":"project-1","title":"Remote project","status":"planned"}]}`, wantOutput: "project-1",
		},
		{
			name: "project get", command: "project get", args: []string{"project-1"},
			flags:   map[string]string{"peer": "remote-lab"},
			wantURI: "/api/peer/context/remote-lab/projects/project-1",
			body:    `{"id":"project-1","title":"Remote project"}`, wantOutput: "Remote project",
		},
		{
			name: "doc list table", command: "doc list",
			flags:      map[string]string{"peer": "remote-lab", "output": "table"},
			wantURI:    "/api/peer/context/remote-lab/docs",
			body:       `{"folders":[{"id":"folder-1","title":"Guides"}],"docs":[{"id":"doc-1","folder_id":"folder-1","title":"Setup","revision":1}]}`,
			wantOutput: "Guides/Setup",
		},
		{
			name: "doc get", command: "doc get", args: []string{"doc-1"},
			flags:   map[string]string{"peer": "remote-lab"},
			wantURI: "/api/peer/context/remote-lab/docs/doc-1",
			body:    `{"id":"doc-1","title":"Setup","content":"Remote doc"}`, wantOutput: "Remote doc",
		},
		{
			name: "doc search table", command: "doc search", args: []string{"runbook"},
			flags:   map[string]string{"peer": "remote-lab", "output": "table"},
			wantURI: "/api/peer/context/remote-lab/docs/search?q=runbook",
			body:    `{"docs":[{"id":"doc-2","title":"Runbook","match_source":"title"}]}`, wantOutput: "Runbook",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodGet {
					t.Errorf("method = %s, want GET", r.Method)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer mat_peer_test" {
					t.Errorf("Authorization = %q, want local task token", got)
				}
				if got := r.URL.RequestURI(); got != tc.wantURI {
					t.Errorf("RequestURI = %q, want %q", got, tc.wantURI)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			// Explicit task identity proves these commands stay available under
			// the daemon's mat_ context instead of a human-only local command gate.
			t.Setenv("MULTICA_SERVER_URL", server.URL)
			t.Setenv("MULTICA_TOKEN", "mat_peer_test")
			t.Setenv("MULTICA_WORKSPACE_ID", "local-workspace")
			t.Setenv("MULTICA_TASK_ID", "local-task")
			t.Setenv("MULTICA_AGENT_ID", "local-agent")

			cmd := newPeerTestCommand()
			for name, value := range tc.flags {
				if err := cmd.Flags().Set(name, value); err != nil {
					t.Fatalf("set --%s: %v", name, err)
				}
			}
			out, err := captureStdout(t, func() error {
				return runPeerTestCommand(cmd, tc.command, tc.args)
			})
			if err != nil {
				t.Fatalf("run %s: %v", tc.command, err)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want 1", requests)
			}
			if !strings.Contains(out, tc.wantOutput) {
				t.Errorf("output %q does not contain %q", out, tc.wantOutput)
			}
			if output, _ := cmd.Flags().GetString("output"); output == "json" {
				var decoded any
				if err := json.Unmarshal([]byte(out), &decoded); err != nil {
					t.Fatalf("stdout is not JSON: %v\n%s", err, out)
				}
			}
			if tc.command == "comment list" {
				for _, removed := range []string{"issue_id", "updated_at", "last_used_at", "attachments"} {
					if strings.Contains(out, removed) {
						t.Errorf("compact output retained %s: %s", removed, out)
					}
				}
			}
		})
	}
}

func TestPeerCommentListThreadTailQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "/api/peer/context/remote-lab/issues/REM-1/comments?tail=30&thread=comment-1"
		if got := r.URL.RequestURI(); got != want {
			t.Errorf("RequestURI = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	t.Setenv("MULTICA_SERVER_URL", server.URL)
	t.Setenv("MULTICA_TOKEN", "mat_peer_test")
	cmd := newPeerTestCommand()
	for name, value := range map[string]string{"peer": "remote-lab", "thread": "comment-1", "tail": "30"} {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := captureStdout(t, func() error {
		return runPeerCommentList(cmd, []string{"REM-1"})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPeerCommandValidation(t *testing.T) {
	t.Run("peer is required", func(t *testing.T) {
		cmd := newPeerTestCommand()
		if err := runPeerIssueList(cmd, nil); err == nil || !strings.Contains(err.Error(), "--peer is required") {
			t.Fatalf("error = %v, want missing --peer", err)
		}
	})
	for _, tc := range []struct {
		name  string
		flags map[string]string
		want  string
	}{
		{name: "tail requires thread", flags: map[string]string{"tail": "30"}, want: "--tail requires --thread"},
		{name: "negative tail", flags: map[string]string{"thread": "comment-1", "tail": "-1"}, want: "--tail must be a non-negative integer"},
		{name: "roots and thread", flags: map[string]string{"roots-only": "true", "thread": "comment-1"}, want: "mutually exclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newPeerTestCommand()
			_ = cmd.Flags().Set("peer", "remote-lab")
			for name, value := range tc.flags {
				_ = cmd.Flags().Set(name, value)
			}
			if err := runPeerCommentList(cmd, []string{"REM-1"}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPeerCommandTreeIsRegisteredAndReadOnly(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"peer", "issue", "list"})
	if err != nil || cmd != peerIssueListCmd {
		t.Fatalf("root peer issue list lookup = %v, %v", cmd, err)
	}
	allowed := map[string]bool{
		"peer": true, "list": true, "context": true, "issue": true,
		"get": true, "search": true, "comment": true, "project": true, "doc": true,
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if !allowed[cmd.Name()] {
			t.Errorf("unexpected peer command %q; peer surface must stay read-only", cmd.Name())
		}
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(peerCmd)
}

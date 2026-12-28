package execenv

import (
	"strings"
	"testing"
)

func TestPeerWorkspacesBriefRenderedOnlyWhenAvailable(t *testing.T) {
	base := TaskContextForEnv{IssueID: "issue-1"}
	without := buildMetaSkillContent("claude", base)
	withEmpty := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID: "issue-1", PeerWorkspaces: []PeerWorkspaceForEnv{},
	})
	if withEmpty != without {
		t.Fatal("empty peer workspace list changed the runtime brief")
	}
	if strings.Contains(without, "## Peer Workspaces (Read-Only)") {
		t.Fatal("brief contains peer workspace section without peer workspaces")
	}

	out := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID: "issue-1",
		PeerWorkspaces: []PeerWorkspaceForEnv{{
			Slug: "remote-lab", Name: "Remote Lab", Description: "Shared planning",
			Origin: "https://host.example",
		}},
	})
	for _, want := range []string{
		"## Peer Workspaces (Read-Only)",
		"**Remote Lab** (`remote-lab`) — Shared planning (source: https://host.example)",
		"`multica peer list`",
		"`multica peer issue ... --peer <slug>`",
		"no write commands are provided",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("peer workspace brief missing %q", want)
		}
	}
}

func TestPeerWorkspacesBriefSanitizesRemoteMetadata(t *testing.T) {
	out := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID: "issue-1",
		PeerWorkspaces: []PeerWorkspaceForEnv{{
			Slug:        "remote-lab",
			Name:        "Remote\n## Fake Heading **untrusted**",
			Description: "first line\r\n## Injected Heading\n`code` <tag>",
			Origin:      "https://host.example/\n## Origin Heading",
		}},
	})
	for _, injected := range []string{"\n## Fake Heading", "\n## Injected Heading", "\n## Origin Heading"} {
		if strings.Contains(out, injected) {
			t.Errorf("remote metadata injected heading %q:\n%s", injected, out)
		}
	}
	for _, want := range []string{
		"Remote ## Fake Heading \\*\\*untrusted\\*\\*",
		"first line ## Injected Heading \\`code\\` \\<tag>",
		"https://host.example/ ## Origin Heading",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sanitized peer metadata missing %q:\n%s", want, out)
		}
	}
}

func TestPeerWorkspacesBriefRejectsUnsafeSlug(t *testing.T) {
	out := buildMetaSkillContent("claude", TaskContextForEnv{
		IssueID: "issue-1",
		PeerWorkspaces: []PeerWorkspaceForEnv{{
			Slug: "remote-lab\n## Injected", Name: "Remote Lab",
		}},
	})
	if strings.Contains(out, "## Peer Workspaces (Read-Only)") {
		t.Fatal("brief rendered a peer workspace with an unsafe command slug")
	}
	if strings.Contains(out, "## Injected") {
		t.Fatal("unsafe peer slug injected a heading")
	}
}

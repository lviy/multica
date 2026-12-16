package inbox

import (
	"os"
	"strings"
	"testing"
)

// TestCreateInboxItemSuppressesWeTalkChatOrigin ensures CreateInboxItem filters
// out member notifications targeting hidden WeTalk backing issues
// (origin_type = 'wetalk_chat') in both the sqlc source and generated SQL.
func TestCreateInboxItemSuppressesWeTalkChatOrigin(t *testing.T) {
	for _, path := range []string{
		"../../pkg/db/queries/inbox.sql",
		"../../pkg/db/generated/inbox.sql.go",
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if !strings.Contains(string(data), "wetalk_issue.origin_type = 'wetalk_chat'") {
			t.Fatalf("%s missing wetalk_chat member inbox suppression guard", path)
		}
	}
}

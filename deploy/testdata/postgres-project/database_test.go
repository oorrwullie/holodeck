// Original synthetic workload for the explicitly authorized host acceptance.
package acceptance

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestPostgres(t *testing.T) {
	if os.Getenv("HOLODECK_POSTGRES_VALIDATION") != "1" {
		t.Skip("ordinary offline validation")
	}
	dsn := os.Getenv("HOLODECK_TEST_DATABASE_URL")
	if dsn == "" || dsn != os.Getenv("SMIDDY_TEST_DATABASE_URL") {
		t.Fatal("missing or inconsistent synthetic database identity")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Prove actual SQL execution, a private Unix socket and exact version.
	sql := "CREATE TEMP TABLE acceptance(n integer); INSERT INTO acceptance VALUES (42); SELECT current_setting('server_version_num'), inet_server_addr() IS NULL, n FROM acceptance;"
	out, err := exec.CommandContext(ctx, "psql", "-X", "-w", "-qAt", "-v", "ON_ERROR_STOP=1", "-d", dsn, "-c", sql).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "170012|t|42" {
		t.Fatalf("unexpected synthetic SQL result: %q (%v)", out, err)
	}
}

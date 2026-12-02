package brands

import (
	"os"
	"strings"
	"testing"

	"github.com/knadh/goyesql/v2"
)

// Upstream's query must keep the anchor ScopeBounceQuery rewrites.
func TestScopeBounceQueryOnUpstream(t *testing.T) {
	b, err := os.ReadFile("../../queries/bounces.sql")
	if err != nil {
		t.Fatal(err)
	}
	qs, err := goyesql.ParseBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	q, ok := qs["query-bounces"]
	if !ok {
		t.Fatal("query-bounces not found")
	}

	out, err := ScopeBounceQuery(q.Query)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "brand_id = $10") {
		t.Errorf("not scoped: %s", out)
	}

	if _, err := ScopeBounceQuery("SELECT 1"); err == nil {
		t.Error("want an error for a query without the anchor")
	}
}

package pullctx

import (
	"context"
	"testing"
)

func TestPendingAction(t *testing.T) {
	ctx := context.Background()
	if _, ok := PendingAction(ctx); ok {
		t.Fatal("plain context carries an action")
	}
	if WithPendingAction(ctx, "") != ctx {
		t.Fatal("empty id changed the context")
	}
	marked := WithPendingAction(ctx, "a1")
	if id, ok := PendingAction(marked); !ok || id != "a1" {
		t.Fatalf("PendingAction = %q, %v", id, ok)
	}
	if !Allows(marked, "a1") || Allows(marked, "a2") || Allows(marked, "") || Allows(ctx, "a1") {
		t.Fatal("Allows wrong")
	}
}

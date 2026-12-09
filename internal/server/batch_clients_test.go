package server

import (
	"context"
	"testing"
	"time"

	"github.com/V3x0rV3x/D3X/internal/crossseed"
)

// Une lecture des clients qui ne rend pas la main après son délai ne retient
// pas la liste : les clients sont dits non lus ; une lecture finie est reprise.
func TestAwaitClients(t *testing.T) {
	unread := func() lotClients { return lotClients{cwarn: clientsWarn([]crossseed.Down{{Name: "Seedbox"}})} }
	lctx, cancel := context.WithCancel(context.Background())
	cancel()
	cc := make(chan lotClients, 1)
	start := time.Now()
	if c := awaitClients(lctx, cc, 20*time.Millisecond, unread); c.cwarn == "" {
		t.Fatalf("lecture muette : %+v", c)
	}
	if time.Since(start) > time.Second {
		t.Fatal("la liste a attendu une lecture muette")
	}
	cc <- lotClients{tagged: true}
	if c := awaitClients(lctx, cc, 20*time.Millisecond, unread); !c.tagged || c.cwarn != "" {
		t.Fatalf("lecture finie : %+v", c)
	}
}

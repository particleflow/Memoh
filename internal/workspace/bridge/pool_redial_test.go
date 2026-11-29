package bridge

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	pb "github.com/felinics/memoh/internal/workspace/bridgepb"
)

func poolEndpoint(t *testing.T) (string, func()) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	pb.RegisterContainerServiceServer(s, &metadataCaptureTestServer{unary: make(chan metadata.MD, 1)})
	go func() { _ = s.Serve(listener) }()
	t.Cleanup(s.Stop)
	return listener.Addr().String(), s.Stop
}

func TestPoolGetRedialsChangedTarget(t *testing.T) {
	target, stop := poolEndpoint(t)
	next, _ := poolEndpoint(t)
	pool := NewPool(func(string) string { return target })
	t.Cleanup(pool.CloseAll)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := pool.Get(ctx, "bot"); err != nil {
		t.Fatal(err)
	}
	stop()
	target = next
	client, err := pool.Get(ctx, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.svc.Stat(ctx, &pb.StatRequest{}); err != nil {
		t.Fatalf("first RPC after target change: %v", err)
	}
}

func TestPoolGetReusesUnchangedTarget(t *testing.T) {
	target, _ := poolEndpoint(t)
	pool := NewPool(func(string) string { return target })
	t.Cleanup(pool.CloseAll)
	first, err := pool.Get(t.Context(), "bot")
	if err != nil {
		t.Fatal(err)
	}
	second, err := pool.Get(t.Context(), "bot")
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatal("unchanged target returned a different client")
	}
}

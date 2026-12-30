package services

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
)

type testDNSDial func(ctx context.Context, network, address string) (net.Conn, error)

// Background Mongo connections read net.DefaultResolver, including ones left by
// an earlier test, so replacing it inside a test is a data race. Install one
// resolver before any test runs and switch only its dial function.
var activeTestDNSDial atomic.Pointer[testDNSDial]

var _ = func() bool {
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if dial := activeTestDNSDial.Load(); dial != nil {
			return (*dial)(ctx, network, address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
	return true
}()

func useTestDNSDial(t *testing.T, dial testDNSDial) {
	t.Helper()
	previous := activeTestDNSDial.Swap(&dial)
	t.Cleanup(func() { activeTestDNSDial.Store(previous) })
}

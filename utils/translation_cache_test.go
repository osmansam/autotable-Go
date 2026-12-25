package utils

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/osmansam/autotableGo/configs"
)

func useTranslationTestRedis(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	server := miniredis.RunT(t)
	previous := configs.RedisClient
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = configs.RedisClient.Close(); configs.RedisClient = previous })
	return server
}

func translationsFor(t *testing.T, tenant, project, locale, fresh string) string {
	t.Helper()
	body, err := CachedRuntimeTranslations(context.Background(), tenant, project, locale, func(context.Context) ([]byte, error) { return []byte(fresh), nil })
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestRuntimeTranslationsAreReadOnceUntilAWrite(t *testing.T) {
	server := useTranslationTestRedis(t)
	if got := translationsFor(t, "t", "p", "tr", "first"); got != "first" {
		t.Fatalf("first read = %q", got)
	}
	if got := translationsFor(t, "t", "p", "tr", "second"); got != "first" {
		t.Fatalf("second read = %q, want the stored catalog", got)
	}
	InvalidateTranslationsAfterWrite(context.Background(), "t", "p")
	if got := translationsFor(t, "t", "p", "tr", "edited"); got != "edited" {
		t.Fatalf("read after a write = %q, want the edit", got)
	}
	server.FastForward(runtimeTranslationCacheTTL + time.Second)
	if got := translationsFor(t, "t", "p", "tr", "later"); got != "later" {
		t.Fatalf("read after expiry = %q", got)
	}
}

func TestRuntimeTranslationsStaySeparate(t *testing.T) {
	useTranslationTestRedis(t)
	translationsFor(t, "t", "p", "tr", "original")
	for _, scope := range [][3]string{{"t", "p", "de"}, {"t", "other", "tr"}, {"other", "p", "tr"}} {
		if got := translationsFor(t, scope[0], scope[1], scope[2], "own"); got != "own" {
			t.Fatalf("%v read another catalog: %q", scope, got)
		}
	}
	InvalidateTranslationsAfterWrite(context.Background(), "t", "other")
	if got := translationsFor(t, "t", "p", "tr", "changed"); got != "original" {
		t.Fatalf("a write in another project cleared this one: %q", got)
	}
}

func TestRuntimeTranslationWriteDuringLoadIsNotHidden(t *testing.T) {
	useTranslationTestRedis(t)
	_, err := CachedRuntimeTranslations(context.Background(), "t", "p", "tr", func(context.Context) ([]byte, error) {
		InvalidateTranslationsAfterWrite(context.Background(), "t", "p")
		return []byte("before the write"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := translationsFor(t, "t", "p", "tr", "after the write"); got != "after the write" {
		t.Fatalf("read = %q, want the newer catalog", got)
	}
}

func TestRuntimeTranslationErrorsAreNotStored(t *testing.T) {
	useTranslationTestRedis(t)
	want := errors.New("database is slow")
	if _, err := CachedRuntimeTranslations(context.Background(), "t", "p", "tr", func(context.Context) ([]byte, error) { return nil, want }); !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
	if got := translationsFor(t, "t", "p", "tr", "recovered"); got != "recovered" {
		t.Fatalf("read = %q", got)
	}
}

func TestRuntimeTranslationsWorkWithoutRedis(t *testing.T) {
	server := useTranslationTestRedis(t)
	server.Close()
	for _, fresh := range []string{"one", "two"} {
		if got := translationsFor(t, "t", "p", "tr", fresh); got != fresh {
			t.Fatalf("read = %q, want %q", got, fresh)
		}
	}
	InvalidateTranslationsAfterWrite(context.Background(), "t", "p")
}

func TestConcurrentRuntimeTranslationReadsShareOneLoad(t *testing.T) {
	useTranslationTestRedis(t)
	var loads atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	load := func(ctx context.Context) ([]byte, error) {
		loads.Add(1)
		close(started)
		<-release
		return []byte("shared"), ctx.Err()
	}
	// The first caller gives up while its load is still running.
	first, giveUp := context.WithCancel(context.Background())
	var wait sync.WaitGroup
	read := func(ctx context.Context) {
		defer wait.Done()
		if body, err := CachedRuntimeTranslations(ctx, "t", "p", "tr", load); err != nil || string(body) != "shared" {
			t.Errorf("read = %q, %v", body, err)
		}
	}
	wait.Add(1)
	go read(first)
	<-started
	giveUp()
	for range 20 {
		wait.Add(1)
		go read(context.Background())
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wait.Wait()
	if got := loads.Load(); got != 1 {
		t.Fatalf("loads = %d, want 1", got)
	}
	if got := translationsFor(t, "t", "p", "tr", "again"); got != "shared" {
		t.Fatalf("stored catalog = %q", got)
	}
}

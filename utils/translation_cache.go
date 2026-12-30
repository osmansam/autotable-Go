package utils

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/osmansam/autotableGo/configs"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/sync/singleflight"
)

const (
	// Every translation write starts a new revision, so this only bounds how long
	// an old catalog can survive if Redis missed that write.
	runtimeTranslationCacheTTL = time.Hour
	// A slow database may need far longer than a caller waits. The read finishes
	// anyway, so the next caller gets the stored catalog.
	runtimeTranslationLoadTimeout = 2 * time.Minute
	translationCacheOpTimeout     = 2 * time.Second
)

var runtimeTranslationLoads singleflight.Group

func translationRevisionKey(tenantID, projectID string) string {
	return fmt.Sprintf("tenant:%s:project:%s:translations:revision", tenantID, projectID)
}

// InvalidateTranslationsAfterWrite makes cached catalogs and workflow results
// from before a committed translation write unreachable. It never fails the write.
func InvalidateTranslationsAfterWrite(ctx context.Context, tenantID, projectID string) {
	InvalidateWorkflowResultsAfterWrite(ctx, tenantID, projectID)
	if tenantID == "" || projectID == "" || configs.RedisClient == nil {
		return
	}
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), translationCacheOpTimeout)
	defer cancel()
	// A unique value, not a counter: a counter restarts if Redis loses the key
	// and could then point at a catalog stored under the same number.
	revision := primitive.NewObjectID().Hex()
	if err := configs.RedisSetValue(bounded, translationRevisionKey(tenantID, projectID), revision, 0); err != nil {
		log.Printf("Translation cache invalidation failed tenant=%s project=%s: %v", tenantID, projectID, err)
	}
}

// translationRevision reports false when Redis cannot answer; the caller must
// then neither read nor write the cache.
func translationRevision(ctx context.Context, tenantID, projectID string) (string, bool) {
	if configs.RedisClient == nil {
		return "", false
	}
	revision, err := configs.RedisGetString(ctx, translationRevisionKey(tenantID, projectID))
	if errors.Is(err, redis.Nil) {
		return "initial", true
	}
	return revision, err == nil
}

// CachedRuntimeTranslations returns the JSON catalog of one locale. Concurrent
// callers share a single load, which continues if they stop waiting.
func CachedRuntimeTranslations(ctx context.Context, tenantID, projectID, locale string, load func(context.Context) ([]byte, error)) ([]byte, error) {
	cacheCtx, cancel := context.WithTimeout(ctx, translationCacheOpTimeout)
	defer cancel()
	// Read before loading: a write during the load moves readers to a new key.
	revision, cacheable := translationRevision(cacheCtx, tenantID, projectID)
	key := fmt.Sprintf("tenant:%s:project:%s:translations:%s:%s", tenantID, projectID, revision, locale)
	if cacheable {
		if cached, err := configs.RedisGetString(cacheCtx, key); err == nil && cached != "" {
			return []byte(cached), nil
		}
	}
	value, err, _ := runtimeTranslationLoads.Do(key, func() (interface{}, error) {
		loadCtx, cancelLoad := context.WithTimeout(context.WithoutCancel(ctx), runtimeTranslationLoadTimeout)
		defer cancelLoad()
		body, err := load(loadCtx)
		if err != nil || !cacheable {
			return body, err
		}
		storeCtx, cancelStore := context.WithTimeout(context.WithoutCancel(ctx), translationCacheOpTimeout)
		defer cancelStore()
		if err := configs.RedisSetValue(storeCtx, key, body, runtimeTranslationCacheTTL); err != nil {
			log.Printf("Translation cache write failed tenant=%s project=%s: %v", tenantID, projectID, err)
		}
		return body, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]byte), nil
}

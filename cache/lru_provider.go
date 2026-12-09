package cache

import (
	"context"
	"errors"

	"github.com/jjmrocha/go-algo/future"
	"github.com/jjmrocha/go-algo/singleflight"
)

// ErrNilProvider is returned by [NewLRUWithProvider] when a nil provider is supplied.
var ErrNilProvider = errors.New("provider cannot be nil")

// Provider is a function that fetches the value for key on a cache miss.
// ctx is the context of the call that missed: the one passed to
// [LRUProvider.GetWithContext], or [context.Background] for [LRUProvider.Get].
// When concurrent calls for the same key share one fetch, ctx is the first
// caller's. It returns the fetched value and nil on success, or the zero value
// and a non-nil error on failure. Errors are not cached; a failed read will be
// retried on the next [LRUProvider.GetWithContext] call for the same key.
type Provider[K comparable, V any] func(ctx context.Context, key K) (V, error)

// LRUProvider wraps an [LRUCache] with a lazy-loading [Provider], implementing
// the cache-aside pattern. On a cache miss the provider is called in a
// background goroutine to read the value, which is then stored in the cache
// for subsequent reads.
//
// Concurrent [LRUProvider.GetWithContext] calls for the same key are deduplicated: only
// one provider invocation runs at a time and its result is shared with all
// callers waiting on the same key.
//
// LRUProvider is safe for concurrent use by multiple goroutines.
type LRUProvider[K comparable, V any] struct {
	cache    *LRUCache[K, V]
	sf       *singleflight.SingleFlight[K, V]
	provider Provider[K, V]
}

// NewLRUWithProvider creates an [LRUProvider] backed by an LRU cache configured
// by the supplied options. [WithCapacity] is required; [WithTTL] is optional.
//
// Returns [ErrNilProvider] if provider is nil, [ErrInvalidCapacity] if
// [WithCapacity] is not provided or its value is less than or equal to zero,
// or [ErrInvalidTTL] if [WithTTL] is provided with a value less than or equal to zero.
func NewLRUWithProvider[K comparable, V any](provider Provider[K, V], opts ...Option) (*LRUProvider[K, V], error) {
	if provider == nil {
		return nil, ErrNilProvider
	}

	lru, err := NewLRUCache[K, V](opts...)
	if err != nil {
		return nil, err
	}

	return &LRUProvider[K, V]{
		cache:    lru,
		provider: provider,
		sf:       singleflight.New[K, V](),
	}, nil
}

// GetWithContext returns the cached value for key. On a cache miss the provider is called
// with ctx in a background goroutine to read the value, which is stored in the cache
// before being returned to all concurrent callers waiting on the same key.
//
// ctx controls how long the caller is willing to wait for the result, and is
// passed to the provider. If ctx is cancelled before the computation completes,
// GetWithContext returns the zero value of V and ctx.Err(). A provider that
// respects ctx then stops too; one that ignores it continues, and its result
// will be available to subsequent calls.
//
// Provider errors are not cached; a subsequent GetWithContext will retry the provider.
func (lp *LRUProvider[K, V]) GetWithContext(ctx context.Context, key K) (V, error) {
	if value, ok := lp.cache.Get(key); ok {
		return value, nil
	}

	return lp.read(ctx, key).AwaitWithContext(ctx)
}

// Get returns the cached value for key, blocking indefinitely until the
// provider completes on a cache miss. It is equivalent to calling
// GetWithContext with context.Background(), which the provider receives.
func (lp *LRUProvider[K, V]) Get(key K) (V, error) {
	if value, ok := lp.cache.Get(key); ok {
		return value, nil
	}

	return lp.read(context.Background(), key).Await()
}

// Exists reports whether key is currently held in the cache.
// It does not affect LRU order.
func (lp *LRUProvider[K, V]) Exists(key K) bool {
	return lp.cache.Exists(key)
}

// Invalidate removes key from the LRU cache. The next [LRUProvider.GetWithContext] for
// that key will invoke the provider. If key is not present, Invalidate is a
// no-op.
//
// Note: if a background computation for key is already in flight when
// Invalidate is called, the computed value will still be inserted into the
// cache once the computation completes.
func (lp *LRUProvider[K, V]) Invalidate(key K) {
	lp.cache.Delete(key)
}

// Len returns the number of entries currently held in the cache.
func (lp *LRUProvider[K, V]) Len() int {
	return lp.cache.Len()
}

// Cap returns the maximum number of entries the cache can hold.
func (lp *LRUProvider[K, V]) Cap() int {
	return lp.cache.Cap()
}

func (lp *LRUProvider[K, V]) read(ctx context.Context, key K) *future.Future[V] {
	fn := func() (V, error) {
		value, err := lp.provider(ctx, key)
		if err != nil {
			var zero V
			return zero, err
		}

		lp.cache.Put(key, value)
		return value, nil
	}

	return lp.sf.Do(key, fn)
}

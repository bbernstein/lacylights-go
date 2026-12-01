// Package session provides session management for authentication.
package session

import (
	"sync"
	"time"
)

// CachedSession represents a session stored in the in-memory cache.
// This provides O(1) lookups without database hits for authenticated requests.
type CachedSession struct {
	UserID    string
	Email     string
	Role      string
	SessionID string
	DeviceID  *string
	ExpiresAt time.Time
	CachedAt  time.Time
}

// Cache provides an in-memory cache for sessions.
// It's designed for O(1) lookups to avoid database hits during authentication.
type Cache struct {
	mu       sync.RWMutex
	cache    map[string]*CachedSession // tokenHash -> session
	maxSize  int
	ttl      time.Duration
	stopChan chan struct{}

	// invalidatedAt records when DeleteByUserID last ran for each user, so
	// SetIfNotInvalidatedSince can refuse to cache a session that was read
	// from the database before that invalidation (go#136). Entries older
	// than ttl are pruned by cleanup.
	invalidatedAt map[string]time.Time // userID -> last invalidation
}

// CacheConfig holds configuration for the session cache.
type CacheConfig struct {
	MaxSize int           // Maximum number of cached sessions (default: 1000)
	TTL     time.Duration // Time-to-live for cached entries (default: 5 minutes)
}

// NewCache creates a new session cache with the given configuration.
func NewCache(cfg CacheConfig) *Cache {
	maxSize := cfg.MaxSize
	if maxSize <= 0 {
		maxSize = 1000
	}

	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	c := &Cache{
		cache:         make(map[string]*CachedSession),
		maxSize:       maxSize,
		ttl:           ttl,
		stopChan:      make(chan struct{}),
		invalidatedAt: make(map[string]time.Time),
	}

	// Start background cleanup goroutine
	go c.cleanupLoop()

	return c
}

// Stop stops the cache cleanup goroutine.
// Call this when shutting down the application to prevent goroutine leaks.
func (c *Cache) Stop() {
	close(c.stopChan)
}

// Get retrieves a session from the cache by token hash.
// Returns nil, false if the session is not found or has expired.
func (c *Cache) Get(tokenHash string) (*CachedSession, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	session, ok := c.cache[tokenHash]
	if !ok {
		return nil, false
	}

	// Check if cache entry has expired (local TTL)
	if time.Since(session.CachedAt) > c.ttl {
		// Entry expired, return not found (will be cleaned up in background)
		return nil, false
	}

	// Check if session itself has expired
	if time.Now().After(session.ExpiresAt) {
		return nil, false
	}

	return session, true
}

// Set stores a session in the cache.
func (c *Cache) Set(tokenHash string, session *CachedSession) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Check if we need to evict entries
	if len(c.cache) >= c.maxSize {
		c.evictOldest()
	}

	session.CachedAt = time.Now()
	c.cache[tokenHash] = session
}

// SetIfNotInvalidatedSince stores a session in the cache unless
// DeleteByUserID ran for the session's user at or after since. Callers pass
// the time they started the database read or write that produced s, so a
// session loaded before its user was logged out or deleted is never put
// back into the cache. It reports whether the session was cached.
func (c *Cache) SetIfNotInvalidatedSince(tokenHash string, s *CachedSession, since time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	// cleanup forgets invalidations older than ttl, so for an operation that
	// started more than ttl ago an invalidation after since may already be
	// gone. Such a fill is refused; the next request reads the database.
	if time.Since(since) > c.ttl {
		return false
	}
	if at, ok := c.invalidatedAt[s.UserID]; ok && !at.Before(since) {
		return false
	}

	if len(c.cache) >= c.maxSize {
		c.evictOldest()
	}

	s.CachedAt = time.Now()
	c.cache[tokenHash] = s
	return true
}

// Delete removes a session from the cache.
func (c *Cache) Delete(tokenHash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.cache, tokenHash)
}

// DeleteByUserID removes all sessions for a user from the cache and records
// the time, so a concurrent read that started earlier cannot re-cache one
// of them through SetIfNotInvalidatedSince.
func (c *Cache) DeleteByUserID(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.invalidatedAt[userID] = time.Now()

	for tokenHash, session := range c.cache {
		if session.UserID == userID {
			delete(c.cache, tokenHash)
		}
	}
}

// DeleteBySessionID removes a specific session from the cache.
func (c *Cache) DeleteBySessionID(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for tokenHash, session := range c.cache {
		if session.SessionID == sessionID {
			delete(c.cache, tokenHash)
		}
	}
}

// Clear removes all sessions from the cache.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache = make(map[string]*CachedSession)
}

// Size returns the current number of cached sessions.
func (c *Cache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.cache)
}

// evictOldest removes the oldest cache entry (by CachedAt time).
// Must be called with lock held.
func (c *Cache) evictOldest() {
	var oldestKey string
	var oldestTime time.Time

	for key, session := range c.cache {
		if oldestKey == "" || session.CachedAt.Before(oldestTime) {
			oldestKey = key
			oldestTime = session.CachedAt
		}
	}

	if oldestKey != "" {
		delete(c.cache, oldestKey)
	}
}

// cleanupLoop periodically removes expired entries from the cache.
func (c *Cache) cleanupLoop() {
	ticker := time.NewTicker(c.ttl / 2)
	defer ticker.Stop()

	for {
		select {
		case <-c.stopChan:
			return
		case <-ticker.C:
			c.cleanup()
		}
	}
}

// cleanup removes expired entries from the cache and forgets user
// invalidations older than the cache TTL.
func (c *Cache) cleanup() {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	for tokenHash, session := range c.cache {
		// Remove if cache TTL expired or session expired
		if time.Since(session.CachedAt) > c.ttl || now.After(session.ExpiresAt) {
			delete(c.cache, tokenHash)
		}
	}
	for userID, at := range c.invalidatedAt {
		if time.Since(at) > c.ttl {
			delete(c.invalidatedAt, userID)
		}
	}
}

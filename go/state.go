package main

import "sync"

type credentialLimiter struct {
	limit int
	sem   chan struct{}
}

var limiterState struct {
	sync.Mutex
	items map[string]*credentialLimiter
}

func init() {
	limiterState.items = map[string]*credentialLimiter{}
}

func acquireCredential(authID string, raw []byte) (func(), error) {
	c, err := readCredential(raw)
	if err != nil {
		return nil, err
	}
	key := authID
	if key == "" {
		key = c.Profile + "\x00" + shortID(c.Access)
	}
	limit := getConfig().MaxConcurrency
	limiterState.Lock()
	entry := limiterState.items[key]
	if entry == nil || entry.limit != limit {
		entry = &credentialLimiter{limit: limit, sem: make(chan struct{}, limit)}
		limiterState.items[key] = entry
	}
	limiterState.Unlock()
	entry.sem <- struct{}{}
	return func() { <-entry.sem }, nil
}

func cleanupState() {
	loginFlows.Lock()
	loginFlows.items = map[string]pendingLogin{}
	loginFlows.Unlock()
	modelCache.Lock()
	modelCache.items = map[string]modelCacheEntry{}
	modelCache.Unlock()
	limiterState.Lock()
	limiterState.items = map[string]*credentialLimiter{}
	limiterState.Unlock()
}

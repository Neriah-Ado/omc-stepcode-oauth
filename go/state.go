package main

import (
	"sync"
	"time"
)

type credentialLimiter struct {
	limit   int
	active  int
	waiters int
}

var limiterState struct {
	sync.Mutex
	cond  *sync.Cond
	items map[string]*credentialLimiter
}

func init() {
	limiterState.items = map[string]*credentialLimiter{}
	limiterState.cond = sync.NewCond(&limiterState.Mutex)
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
	limiterState.Lock()
	defer limiterState.Unlock()
	entry := limiterState.items[key]
	if entry == nil {
		entry = &credentialLimiter{limit: getConfig().MaxConcurrency}
		limiterState.items[key] = entry
	}
	for entry.active >= entry.limit {
		entry.waiters++
		limiterState.cond.Wait()
		entry.waiters--
	}
	entry.active++
	var once sync.Once
	return func() {
		once.Do(func() {
			limiterState.Lock()
			entry.active--
			if entry.active == 0 && entry.waiters == 0 {
				delete(limiterState.items, key)
			}
			limiterState.cond.Broadcast()
			limiterState.Unlock()
		})
	}, nil
}

func publishConfig(cfg pluginConfig) {
	limiterState.Lock()
	configState.Lock()
	configState.value = cfg
	for _, entry := range limiterState.items {
		entry.limit = cfg.MaxConcurrency
	}
	limiterState.cond.Broadcast()
	configState.Unlock()
	limiterState.Unlock()
}

func cleanupState() {
	loginFlows.Lock()
	loginFlows.items = map[string]pendingLogin{}
	loginFlows.generation++
	loginFlows.Unlock()
	modelCache.Lock()
	modelCache.items = map[string]modelCacheEntry{}
	modelCache.flights = map[string]chan struct{}{}
	modelCache.attempts = map[string]time.Time{}
	modelCache.waiters = map[string]int{}
	modelCache.generation++
	modelCache.Unlock()
}

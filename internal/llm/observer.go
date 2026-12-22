package llm

import "sync/atomic"

// Observer is told the outcome of every request that was sent to a provider.
type Observer func(p Provider, err error)

var observer atomic.Pointer[Observer]

// SetObserver installs (or with nil removes) the call observer.
func SetObserver(o Observer) {
	if o == nil {
		observer.Store(nil)
		return
	}
	observer.Store(&o)
}

func observe(p Provider, err error) {
	if o := observer.Load(); o != nil {
		(*o)(p, err)
	}
}

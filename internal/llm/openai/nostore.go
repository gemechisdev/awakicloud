package openai

import "context"

type noStoreKey struct{}

// WithNoStore asks the Responses API not to retain this request server-side.
func WithNoStore(ctx context.Context) context.Context {
	return context.WithValue(ctx, noStoreKey{}, true)
}

func shouldStore(ctx context.Context) bool {
	off, _ := ctx.Value(noStoreKey{}).(bool)
	return !off
}

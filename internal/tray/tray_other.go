//go:build !windows && !(darwin && cgo)

package tray

import "context"

// Run blocks until ctx is canceled on platforms without a native tray implementation.
func Run(ctx context.Context, _ Config) {
	<-ctx.Done()
}

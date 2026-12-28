//go:build darwin

package main

import (
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/platform/darwin"
)

func newPlatformDriver() platform.Driver {
	return darwin.New()
}

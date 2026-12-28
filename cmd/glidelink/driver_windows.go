//go:build windows

package main

import (
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/platform/windows"
)

func newPlatformDriver() platform.Driver {
	return windows.New()
}

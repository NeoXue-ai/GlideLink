//go:build !darwin && !windows

package main

import (
	"github.com/NeoXue-ai/GlideLink/internal/platform"
	"github.com/NeoXue-ai/GlideLink/internal/platform/mock"
)

func newPlatformDriver() platform.Driver {
	return mock.New(1920, 1080)
}

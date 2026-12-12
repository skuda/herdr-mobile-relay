//go:build !linux

package panesize

import (
	"context"
	"strconv"

	"github.com/0cv/herdr-mobile-relay/internal/childenv"
)

func platformTTYResolver() TTYResolver {
	return psTTYResolver{}
}

type psTTYResolver struct{}

func (psTTYResolver) TTYPath(ctx context.Context, pid int) (string, error) {
	if pid <= 0 {
		return "", ErrTTYUnavailable
	}
	output, err := childenv.CommandContext(ctx, "ps", "-o", "tty=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", ErrTTYUnavailable
	}
	return ttyPath(output)
}

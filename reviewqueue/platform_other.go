//go:build !linux

package reviewqueue

import (
	"context"
	"os"
)

var errUncontained = ErrUnavailable

func secureConfig(string) error { return ErrUnavailable }

func checkIsolation() error                       { return ErrUnavailable }
func secureQueue(*os.Root) error                  { return ErrUnavailable }
func syncQueue(*os.Root) error                    { return ErrUnavailable }
func lockQueue(*os.Root) (func(), error)          { return nil, ErrUnavailable }
func nextUID(*os.Root) (uint32, error)            { return 0, ErrUnavailable }
func openProgram([]string) (*os.File, error)      { return nil, ErrUnavailable }
func probeIdentity(context.Context, uint32) error { return ErrUnavailable }
func execute(context.Context, *os.Root, Config, *os.File, Request, uint32) (*CLIResult, error) {
	return nil, ErrUnavailable
}
func queuePlatform() bool                   { return false }
func safeQueueParent(os.FileInfo) bool      { return false }
func safeQueueEntry(os.FileInfo, bool) bool { return false }

func Internal(args []string) (bool, error) {
	return len(args) > 0 && (args[0] == "review-worker-probe" || args[0] == "review-worker-exec"), ErrUnavailable
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"gondar/reviewqueue"
)

func runReviewWorker(args []string) int {
	f := flag.NewFlagSet("review-worker", flag.ContinueOnError)
	configFile := f.String("config", "", "root拥有的CLI argv与队列JSON配置绝对路径")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if f.NArg() != 0 || *configFile == "" {
		fmt.Fprintln(os.Stderr, "用法：gondar review-worker --config /etc/gondar-review/worker.json")
		return 2
	}
	cfg, err := reviewqueue.LoadConfig(*configFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "复核worker配置无效：", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err = reviewqueue.Run(ctx, cfg); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "复核worker拒绝或退出：", err)
		return 1
	}
	return 0
}

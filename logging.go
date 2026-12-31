package wallet

import (
	"context"
	"log/slog"
	"math"
	"time"
)

// discard receives the messages of a wallet without a logger.
var discard = slog.New(slog.DiscardHandler)

// log returns the logger of the wallet. It is never nil. Messages contain only
// counts, durations and states. They never include addresses, amounts,
// identifiers, labels, paths or keys.
func (w *Wallet) log() *slog.Logger {
	if w.logger == nil {
		return discard
	}
	return w.logger
}

// progressInterval separates two messages about the same operation.
const progressInterval = 10 * time.Second

// scan measures an operation that goes through the addresses of a wallet.
type scan struct {
	log         *slog.Logger
	message     string
	start, last time.Time
}

// scan starts to measure an operation.
func (w *Wallet) scan(message string) *scan {
	now := time.Now()
	return &scan{w.log(), message, now, now}
}

// step reports the addresses already processed if the interval has passed. An
// operation that ends earlier adds no messages.
func (s *scan) step(done, total uint64) {
	now := time.Now()
	if now.Sub(s.last) < progressInterval {
		return
	}
	s.last = now
	s.log.Info(s.message, "done", done, "total", total, "percent", percent(done, total), "elapsed", now.Sub(s.start).Round(time.Second))
}

// finish records the result of the operation. It uses the info level only if
// step had time to report something.
func (s *scan) finish(message string, args ...any) {
	level := slog.LevelDebug
	if s.last != s.start {
		level = slog.LevelInfo
	}
	s.log.Log(context.Background(), level, message, append(args, "duration", time.Since(s.start).Round(time.Millisecond))...)
}

// percent rounds down to two decimals, so that only a finished operation shows
// 100.
func percent(done, total uint64) float64 {
	if done >= total {
		return 100
	}
	return math.Floor(float64(done)/float64(total)*10000) / 100
}

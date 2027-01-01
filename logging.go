package wallet

import (
	"context"
	"log/slog"
	"math"
	"time"

	api "galben.org/node/walletapi"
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

// statusChange groups the transactions of one type that made the same change.
type statusChange struct {
	kind             string
	previous, status TransactionStatus
}

// typeName returns the stable name of a transaction type of this wallet.
func typeName(code uint8) string {
	switch code {
	case api.TypeTransfer:
		return "transfer"
	case api.TypeBatchTransfer:
		return "batch_transfer"
	case api.TypeGenesisWithdrawal:
		return "genesis_withdrawal"
	case api.TypeStakeDeposit:
		return "stake_deposit"
	}
	return "other"
}

// logStatusChanges reports the transactions created by this wallet that were
// confirmed or discarded, or that left the active chain. A rejected or expired
// one never arrived, so it is a warning.
func (w *Wallet) logStatusChanges(before, after []Record) {
	previous := make(map[ID]TransactionStatus, len(before))
	for _, r := range before {
		previous[r.ID] = r.Status
	}
	var order []statusChange
	counts := make(map[statusChange]int)
	for _, r := range after {
		old, known := previous[r.ID]
		if !r.Local || !known || old == r.Status {
			continue
		}
		switch r.Status {
		case StatusConfirmed, StatusRejected, StatusExpired, StatusReplaced, StatusOrphaned:
		default:
			continue
		}
		c := statusChange{typeName(r.Type), old, r.Status}
		if counts[c] == 0 {
			order = append(order, c)
		}
		counts[c]++
	}
	for _, c := range order {
		level := slog.LevelInfo
		if c.status == StatusRejected || c.status == StatusExpired {
			level = slog.LevelWarn
		}
		w.log().Log(context.Background(), level, "[wallet] Transaction status changed", "type", c.kind, "previous", string(c.previous), "status", string(c.status), "transactions", counts[c])
	}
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

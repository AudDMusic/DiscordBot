package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/Mihonarium/discordgo"
	"github.com/getsentry/sentry-go"
)

const (
	// gatewayAckTimeout is how old the last acknowledged heartbeat can be. Discord acknowledges
	// one about every 40 seconds, and the library reconnects by itself after a few are missed.
	gatewayAckTimeout = 3 * time.Minute
	// gatewayStallLimit is how many checks in a row (one a minute) a shard can fail before the
	// bot gives up on the library recovering and exits, so that the service manager restarts it.
	gatewayStallLimit = 5
	// exitStalled is the exit status for that.
	exitStalled = 1
)

// gatewayStalled reports whether a shard's connection to Discord looks dead: no heartbeat has been
// acknowledged for a while, or the library is holding the session's lock, which it does while it
// connects. It never waits for that lock: a library stuck with it must not stop the check.
func gatewayStalled(s *discordgo.Session, now time.Time) bool {
	if !s.TryRLock() {
		return true
	}
	lastAck := s.LastHeartbeatAck
	s.RUnlock()
	return now.Sub(lastAck) > gatewayAckTimeout
}

// stalledShard returns the number of a shard that has failed gatewayStallLimit checks in a row,
// or -1. It is called once a minute by the janitor, and only by it.
func (b *Bot) stalledShard(now time.Time) int {
	b.sessionsMu.RLock()
	sessions := append([]*discordgo.Session(nil), b.sessions...)
	b.sessionsMu.RUnlock()
	for len(b.stalledChecks) < len(sessions) {
		b.stalledChecks = append(b.stalledChecks, 0)
	}
	for i, s := range sessions {
		if !gatewayStalled(s, now) {
			b.stalledChecks[i] = 0
			continue
		}
		if b.stalledChecks[i]++; b.stalledChecks[i] >= gatewayStallLimit {
			return i
		}
	}
	return -1
}

// exitIfStalled ends the process when a shard has lost its connection to Discord and the library
// hasn't brought it back. A bot that is running but not connected answers nobody and looks fine
// to the service manager, so it is better to exit and be started again.
func (b *Bot) exitIfStalled() {
	shard := b.stalledShard(time.Now())
	if shard < 0 {
		return
	}
	err := fmt.Errorf("shard %d has had no working connection to Discord for %d minutes; exiting to be restarted", shard+1, gatewayStallLimit)
	log.Println(err)
	sentry.CaptureException(err)
	sentry.Flush(3 * time.Second)
	os.Exit(exitStalled)
}

// waitForSessionBudget keeps the bot from using up the gateway sessions Discord allows per day
// (it resets the token of a bot that does). If the bot is restarting in a loop and few are left,
// it waits for the limit to reset before connecting.
func waitForSessionBudget(ctx context.Context, limit discordgo.SessionInformation, shards int) error {
	reserve := max(limit.Total/20, 20)
	if limit.Total == 0 || limit.Remaining >= shards+reserve {
		return nil
	}
	wait := time.Duration(limit.ResetAfter)*time.Millisecond + 5*time.Second
	log.Printf("Only %d of the %d gateway sessions Discord allows per day are left, which means the bot has been restarting "+
		"a lot. Waiting %s for the limit to reset before connecting.", limit.Remaining, limit.Total, wait.Round(time.Minute))
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

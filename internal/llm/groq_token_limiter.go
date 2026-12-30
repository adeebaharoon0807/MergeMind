package llm

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const groqTokenWindow = time.Minute

type groqTokenReservation struct {
	id            uint64
	tokens        int
	expiresAt     time.Time
	pending       bool
	serverTracked bool
}

type groqTokenLimiter struct {
	mu sync.Mutex

	limit        int
	reservations []groqTokenReservation
	nextID       uint64

	serverKnown     bool
	serverRemaining int
	serverResetAt   time.Time

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

func newGroqTokenLimiter(limit int) *groqTokenLimiter {
	return &groqTokenLimiter{
		limit: limit,
		now:   time.Now,
		sleep: sleepContext,
	}
}

func (l *groqTokenLimiter) reserve(ctx context.Context, tokens int) (uint64, error) {
	if tokens < 1 {
		tokens = 1
	}
	if tokens > l.limit {
		return 0, fmt.Errorf("%w: estimated Groq request needs %d tokens, TPM budget is %d",
			ErrInvalidRequest, tokens, l.limit)
	}

	for {
		now := l.now()
		l.mu.Lock()
		l.prune(now)

		if l.serverKnown && now.Before(l.serverResetAt) {
			if l.serverRemaining >= tokens {
				l.serverRemaining -= tokens
				id := l.addReservation(tokens, now, true)
				l.mu.Unlock()
				return id, nil
			}
			wait := l.serverResetAt.Sub(now)
			l.mu.Unlock()
			if err := l.sleep(ctx, wait); err != nil {
				return 0, err
			}
			continue
		}

		if l.serverKnown {
			l.clearServerWindow()
		}
		used := 0
		var earliest time.Time
		for _, reservation := range l.reservations {
			used += reservation.tokens
			if !reservation.pending && (earliest.IsZero() || reservation.expiresAt.Before(earliest)) {
				earliest = reservation.expiresAt
			}
		}
		if used+tokens <= l.limit {
			id := l.addReservation(tokens, now, true)
			l.mu.Unlock()
			return id, nil
		}
		wait := time.Second
		if !earliest.IsZero() && earliest.After(now) {
			wait = earliest.Sub(now)
		}
		l.mu.Unlock()
		if err := l.sleep(ctx, wait); err != nil {
			return 0, err
		}
	}
}

func (l *groqTokenLimiter) addReservation(tokens int, now time.Time, pending bool) uint64 {
	l.nextID++
	reservation := groqTokenReservation{
		id:      l.nextID,
		tokens:  tokens,
		pending: pending,
	}
	if !pending {
		reservation.expiresAt = now.Add(groqTokenWindow)
	}
	l.reservations = append(l.reservations, reservation)
	return reservation.id
}

func (l *groqTokenLimiter) markSent(id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.reservations {
		if l.reservations[i].id == id {
			l.reservations[i].pending = false
			l.reservations[i].expiresAt = l.now().Add(groqTokenWindow)
			return
		}
	}
}

func (l *groqTokenLimiter) cancel(id uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.reservations {
		if l.reservations[i].id == id && l.reservations[i].pending {
			l.reservations = append(l.reservations[:i], l.reservations[i+1:]...)
			return
		}
	}
}

func (l *groqTokenLimiter) update(id uint64, actualTokens int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.reservations {
		if l.reservations[i].id == id && actualTokens > l.reservations[i].tokens {
			l.reservations[i].tokens = actualTokens
			return
		}
	}
}

func (l *groqTokenLimiter) observe(headers http.Header) {
	remaining, err := strconv.Atoi(strings.TrimSpace(headers.Get("x-ratelimit-remaining-tokens")))
	if err != nil || remaining < 0 {
		return
	}
	reset, err := time.ParseDuration(strings.TrimSpace(headers.Get("x-ratelimit-reset-tokens")))
	if err != nil || reset <= 0 {
		reset = groqTokenWindow
	}

	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.serverKnown = true
	l.serverRemaining = min(remaining, l.limit)
	l.serverResetAt = now.Add(reset)
	for i := range l.reservations {
		if l.reservations[i].pending {
			l.serverRemaining -= l.reservations[i].tokens
		} else {
			l.reservations[i].serverTracked = true
		}
	}
	if l.serverRemaining < 0 {
		l.serverRemaining = 0
	}
}

func (l *groqTokenLimiter) prune(now time.Time) {
	if l.serverKnown && !now.Before(l.serverResetAt) {
		l.clearServerWindow()
	}
	kept := l.reservations[:0]
	for _, reservation := range l.reservations {
		if reservation.pending || reservation.expiresAt.After(now) {
			kept = append(kept, reservation)
		}
	}
	l.reservations = kept
}

func (l *groqTokenLimiter) clearServerWindow() {
	l.serverKnown = false
	l.serverRemaining = 0
	l.serverResetAt = time.Time{}
	kept := l.reservations[:0]
	for _, reservation := range l.reservations {
		if !reservation.serverTracked {
			kept = append(kept, reservation)
		}
	}
	l.reservations = kept
}

// Copyright (c) 2025-2026 Oleg Ivanchenko
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/olegiv/ocms-go/internal/demo"
	"github.com/olegiv/ocms-go/internal/idempotency"
	"github.com/olegiv/ocms-go/internal/model"
	"github.com/olegiv/ocms-go/internal/pagewrite"
	"github.com/olegiv/ocms-go/internal/provenance"
	"github.com/olegiv/ocms-go/internal/review"
	"github.com/olegiv/ocms-go/internal/service"
	"github.com/olegiv/ocms-go/internal/store"
	"github.com/olegiv/ocms-go/internal/webhook"
)

// errNoLongerDue reports a page published, unscheduled or rescheduled to a
// later time after processScheduledPages listed it.
var errNoLongerDue = errors.New("page no longer due for publishing")

// errScheduleCancelled reports a due page whose content failed publication
// validation: its schedule was cleared and a warning event recorded.
var errScheduleCancelled = errors.New("scheduled publication cancelled")

// Scheduler handles scheduled tasks like publishing pages.
type Scheduler struct {
	db       *sql.DB
	cron     *cron.Cron
	logger   *slog.Logger
	registry *Registry
	webhooks webhook.EventDispatcher
}

// New creates a new scheduler instance.
func New(db *sql.DB, logger *slog.Logger, registry *Registry) *Scheduler {
	return &Scheduler{
		db:       db,
		cron:     cron.New(),
		logger:   logger,
		registry: registry,
	}
}

// SetWebhookDispatcher makes scheduled publishing send the page.published
// webhook event the admin UI's publish toggle sends. Call it before Start.
func (s *Scheduler) SetWebhookDispatcher(d webhook.EventDispatcher) {
	s.webhooks = d
}

// Cron returns the cron instance.
func (s *Scheduler) Cron() *cron.Cron {
	return s.cron
}

// Start begins the scheduler with a job to check for scheduled pages every minute.
func (s *Scheduler) Start() error {
	const (
		defaultSchedule = "* * * * *"
		jobSource       = "core"
		jobName         = "scheduled_pages"
	)

	schedule := defaultSchedule
	if s.registry != nil {
		schedule = s.registry.GetEffectiveSchedule(jobSource, jobName, defaultSchedule)
	}

	jobFunc := func() {
		if err := s.processScheduledPages(); err != nil {
			s.logger.Error("failed to process scheduled pages", "error", err)
		}
	}

	entryID, err := s.cron.AddFunc(schedule, jobFunc)
	if err != nil {
		return err
	}

	if s.registry != nil {
		s.registry.Register(
			jobSource, jobName,
			"Publish pages scheduled for publishing",
			defaultSchedule,
			s.cron, entryID, jobFunc,
			func() error { return s.processScheduledPages() },
		)
	}

	s.cron.Start()
	s.logger.Info("scheduler started", "jobs", len(s.cron.Entries()))
	return nil
}

// Stop gracefully stops the scheduler.
func (s *Scheduler) Stop() {
	ctx := s.cron.Stop()
	<-ctx.Done()
	s.logger.Info("scheduler stopped")
}

// processScheduledPages checks for pages due for publishing and publishes them.
func (s *Scheduler) processScheduledPages() error {
	ctx := context.Background()
	queries := store.New(s.db)

	// Successful replay payloads expire after seven days. Compact them while
	// retaining the permanent key/hash/entity tombstone; retries never re-execute.
	// Compaction is housekeeping: a failure must not hold back due pages.
	// Even a zero-row UPDATE takes SQLite's writer lock. Use the partial
	// index to skip idle runs, then recheck the cutoff in the UPDATE.
	cutoff := time.Now().UTC().Add(-idempotency.ReplayWindow)
	due, err := queries.HasExpiredReplayPayloads(ctx, cutoff)
	if err == nil && due != 0 {
		err = queries.CompactIdempotencyKeys(ctx, cutoff)
	}
	if err != nil {
		s.logger.Error("failed to compact page write replays; publishing continues", "error", err)
	}

	// Get pages scheduled to be published up to now
	now := time.Now()
	pages, err := queries.GetScheduledPagesForPublishing(ctx, sql.NullTime{
		Time:  now,
		Valid: true,
	})
	if err != nil {
		return err
	}

	if len(pages) == 0 {
		return nil
	}

	s.logger.Info("processing scheduled pages", "count", len(pages))

	for _, page := range pages {
		if err := s.publishPage(ctx, queries, page, now); err != nil {
			if errors.Is(err, errNoLongerDue) {
				s.logger.Info("skipped scheduled page changed since it was listed", "page_id", page.ID)
				continue
			}
			if errors.Is(err, errScheduleCancelled) {
				s.logger.Warn("cancelled scheduled publication: page failed publication validation", "page_id", page.ID)
				continue
			}
			s.logger.Error("failed to publish scheduled page",
				"page_id", page.ID,
				"page_title", page.Title,
				"error", err,
			)
			continue
		}

		s.logger.Info("published scheduled page",
			"page_id", page.ID,
			"page_title", page.Title,
			"scheduled_at", page.ScheduledAt.Time,
		)
	}

	return nil
}

// publishPage publishes a single scheduled page, logs the event and sends the
// page.published webhook event. It returns errNoLongerDue, and does nothing
// else, when the page is no longer a draft due by now, and
// errScheduleCancelled when its AI content failed publication validation and
// cancelSchedule ended the schedule.
func (s *Scheduler) publishPage(ctx context.Context, queries *store.Queries, page store.Page, now time.Time) error {
	work, err := pagewrite.InTx(ctx, s.db, provenance.Principal{Source: "system", Transport: "scheduler"}, func(work *pagewrite.Tx) error {
		if _, err := work.TrackSystem(ctx, page.ID); err != nil {
			return err
		}
		current, err := work.Q.GetPageByID(ctx, page.ID)
		if err != nil {
			return err
		}
		if err = review.ValidatePublication(ctx, work.Q, current); err != nil {
			return err
		}
		_, err = work.Q.PublishScheduledPage(ctx, store.PublishScheduledPageParams{
			PublishedAt: sql.NullTime{Time: now, Valid: true},
			UpdatedAt:   now,
			ID:          page.ID,
			ScheduledAt: sql.NullTime{Time: now, Valid: true},
		})
		if errors.Is(err, sql.ErrNoRows) {
			return errNoLongerDue
		}
		return err

	})
	if errors.Is(err, review.ErrHardValidation) {
		// Retrying cannot help until someone edits the page, so end the
		// schedule and say why instead of failing again every minute.
		return s.cancelSchedule(ctx, page, now)
	}
	if err != nil {
		return err
	}
	published := work.Pages[page.ID]
	_ = queries // retained parameter for existing callers; writes use the transaction.

	s.logPageEvent(ctx, queries, model.EventLevelInfo, "Page published automatically by scheduler: "+page.Title, map[string]any{
		"page_id":      page.ID,
		"page_title":   page.Title,
		"page_slug":    page.Slug,
		"scheduled_at": page.ScheduledAt.Time.Format(time.RFC3339),
		"published_at": now.Format(time.RFC3339),
	}, now)
	if s.webhooks != nil {
		webhook.DispatchPageEvent(ctx, s.webhooks, model.EventPagePublished, published, "")
	}

	return nil
}

// cancelSchedule clears the schedule of a due page that failed publication
// validation and records one warning event. The page stays a draft. It
// returns errNoLongerDue when the page changed since it was listed.
func (s *Scheduler) cancelSchedule(ctx context.Context, page store.Page, now time.Time) error {
	_, err := pagewrite.InTx(ctx, s.db, provenance.Principal{Source: "system", Transport: "scheduler"}, func(work *pagewrite.Tx) error {
		current, err := work.TrackSystem(ctx, page.ID)
		if err != nil {
			return err
		}
		// A save since the failed attempt may have fixed the content.
		if current.Revision != page.Revision || current.Status != model.PageStatusDraft || !current.ScheduledAt.Valid || current.ScheduledAt.Time.After(now) {
			return errNoLongerDue
		}
		return work.Q.ClearPageScheduledAt(ctx, store.ClearPageScheduledAtParams{UpdatedAt: now, ID: page.ID})
	})
	if err != nil {
		return err
	}
	s.logPageEvent(ctx, store.New(s.db), model.EventLevelWarning, "Scheduled publication cancelled: the page failed publication validation: "+page.Title, map[string]any{
		"page_id":      page.ID,
		"page_title":   page.Title,
		"scheduled_at": page.ScheduledAt.Time.Format(time.RFC3339),
	}, now)
	return errScheduleCancelled
}

// logPageEvent records a system page event (no user) in the Event Log. A
// failure is logged outside the Event Log it failed to write.
func (s *Scheduler) logPageEvent(ctx context.Context, queries *store.Queries, level, message string, metadata map[string]any, now time.Time) {
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		s.logger.Warn("failed to encode scheduler event metadata", "event", message, "error", err)
		metadataJSON = []byte("{}")
	}
	if _, err = queries.CreateEvent(ctx, store.CreateEventParams{
		Level: level, Category: model.EventCategoryPage, Message: message,
		Metadata: string(metadataJSON), CreatedAt: now,
	}); err != nil {
		// Kept out of the Event Log it failed to write (service.WithoutEventLog).
		s.logger.WarnContext(service.WithoutEventLog(ctx), "failed to log scheduler page event", "event", message, "error", err)
	}
}

// AddDemoReset registers a daily job at 01:00 UTC that resets the demo
// database and uploads, then sends SIGTERM for a clean restart.
func (s *Scheduler) AddDemoReset(dbPath, uploadsDir, dataDir string) error {
	const (
		defaultSchedule = "0 1 * * *"
		jobSource       = "core"
		jobName         = "demo_reset"
	)

	schedule := defaultSchedule
	if s.registry != nil {
		schedule = s.registry.GetEffectiveSchedule(jobSource, jobName, defaultSchedule)
	}

	jobFunc := func() {
		s.logger.Info("starting scheduled demo reset")
		if err := demo.Reset(dbPath, uploadsDir, dataDir); err != nil {
			s.logger.Error("scheduled demo reset failed", "error", err)
			return
		}
		s.logger.Info("demo reset complete, sending SIGTERM for restart")
		p, _ := os.FindProcess(os.Getpid())
		_ = p.Signal(syscall.SIGTERM)
	}

	entryID, err := s.cron.AddFunc(schedule, jobFunc)
	if err != nil {
		return err
	}

	if s.registry != nil {
		// No manual trigger for demo reset — it sends SIGTERM
		s.registry.Register(
			jobSource, jobName,
			"Reset demo data daily at 01:00 UTC",
			defaultSchedule,
			s.cron, entryID, jobFunc, nil,
		)
	}

	return nil
}

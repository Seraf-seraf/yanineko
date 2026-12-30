package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
	_ "turso.tech/database/tursogo"
)

func TestImageOrderNumberCollisionKeepsOriginalOrder(t *testing.T) {
	ctx := t.Context()
	store := openImageTestStore(t, ":memory:")
	first := imageTestOrder("original-order", 1, 2001, time.Now())
	first.PublicNumber = "HG23NZ"
	if _, err := store.CreateImage(ctx, first); err != nil {
		t.Fatal(err)
	}
	other := imageTestOrder("another-order", first.BotID, 2002, first.CreatedAt)
	other.SourceID++
	other.PublicNumber = first.PublicNumber
	if _, err := store.CreateImage(ctx, other); !errors.Is(err, app.ErrOrderNumberTaken) {
		t.Fatalf("number conflict = %v", err)
	}
	original, err := store.ImageByID(ctx, first.BotID, "hg23nz")
	if err != nil || original.ID != first.ID {
		t.Fatalf("original order = %q, err = %v", original.ID, err)
	}
}

func TestImageOrderMigrationAndCAS(t *testing.T) {
	ctx := context.Background()
	store := openImageTestStore(t, ":memory:")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	first := imageTestOrder("order-one", 1, 2001, now)
	created, err := store.CreateImage(ctx, first)
	if err != nil || created.Version != first.Version {
		t.Fatalf("create = (%+v, %v)", created, err)
	}
	duplicate := imageTestOrder("order-two", 1, 2001, now)
	duplicate.UpdateID = first.UpdateID
	duplicate.SourceID = first.SourceID
	replayed, err := store.CreateImage(ctx, duplicate)
	if err != nil || replayed.ID != first.ID {
		t.Fatalf("duplicate webhook result = (%+v, %v), want original order", replayed, err)
	}
	if _, err := store.ImageByID(ctx, 22, first.ID); !errors.Is(err, app.ErrOrderNotFound) {
		t.Fatalf("wrong bot read error = %v", err)
	}

	offering := first
	offering.State = domain.Offering
	offering.Version++
	offering.NextAt = first.ChooseBy
	offering.Owner = "offer-owner"
	if err := store.SaveImage(ctx, first, offering, func() time.Time { return now }); err != nil {
		t.Fatalf("claim offer = %v", err)
	}
	old := offering
	old.State = domain.Offered
	old.Version++
	old.CardID = 33
	old.NextAt = first.ChooseBy
	old.Owner = ""
	if err := store.SaveImage(ctx, offering, old, func() time.Time { return now }); err != nil {
		t.Fatalf("finish offer = %v", err)
	}
	now = first.ChooseBy
	expired := old
	expired.State = domain.Queued
	expired.Version++
	if err := store.SaveImage(ctx, old, expired, func() time.Time { return now }); !errors.Is(err, app.ErrOrderChanged) {
		t.Fatalf("choice at deadline error = %v, want ErrOrderChanged", err)
	}
	read, err := store.ImageByID(ctx, first.BotID, first.ID)
	if err != nil || read.State != domain.Offered || read.CardID != 33 || read.JPEG != nil {
		t.Fatalf("metadata read = (%+v, %v)", read, err)
	}
	if _, err := store.NextImage(ctx, first.BotID, now.Add(-time.Nanosecond)); !errors.Is(err, app.ErrOrderNotFound) {
		t.Fatalf("not due error = %v, want ErrOrderNotFound", err)
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatalf("repeat migration = %v", err)
	}
}

func TestImageOrderMigrationFromSchema004PreservesConversation(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("turso", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	store := newStore(db)
	t.Cleanup(func() { _ = store.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TABLE yanineko_schema_migrations(version INTEGER PRIMARY KEY, applied_at REAL NOT NULL DEFAULT (julianday('now')))`); err != nil {
		t.Fatal(err)
	}
	for version, name := range []string{"migrations/001_initial.sql", "migrations/002_model_contexts.sql", "migrations/003_archive_order.sql", "migrations/004_authors.sql"} {
		script, err := migrationFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range strings.Split(string(script), ";") {
			if statement = strings.TrimSpace(statement); statement != "" {
				if _, err := db.ExecContext(ctx, statement); err != nil {
					t.Fatalf("apply %s: %v", name, err)
				}
			}
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO yanineko_schema_migrations(version) VALUES(?)`, version+1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversations(chat_id,thread_id,last_update_id,version) VALUES(-100,2,7,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO conversation_messages(chat_id,thread_id,update_id,role,content,archive_order,author_id)
 VALUES(-100,2,7,'user','old dialog',1,456)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO model_contexts(chat_id,thread_id,through_message_order,items_json) VALUES(-100,2,1,'[]')`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatalf("apply 005: %v", err)
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatalf("repeat 005: %v", err)
	}
	var messages, contexts, applied int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM conversation_messages WHERE chat_id=-100 AND thread_id=2 AND content='old dialog' AND author_id=456 AND profile_id='default'`).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM model_contexts WHERE chat_id=-100 AND thread_id=2 AND through_message_order=1 AND items_json='[]' AND profile_id='default'`).Scan(&contexts); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM yanineko_schema_migrations WHERE version=5`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if messages != 1 || contexts != 1 || applied != 1 {
		t.Fatalf("migration retained messages=%d contexts=%d version005=%d", messages, contexts, applied)
	}
}

func TestImageOrderWebhookRetryAfterCleanup(t *testing.T) {
	ctx := context.Background()
	store := openImageTestStore(t, ":memory:")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	order := imageTestOrder("retry-cleanup", 2, 2601, now)
	if _, err := store.CreateImage(ctx, order); err != nil {
		t.Fatal(err)
	}
	offering := order
	offering.State, offering.Owner, offering.Version = domain.Offering, "worker-1", order.Version+1
	offering.NextAt, offering.LeaseUntil = offering.ChooseBy, now.Add(time.Second)
	if err := store.SaveImage(ctx, order, offering, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	offered := offering
	offered.State, offered.Owner, offered.Version, offered.CardID = domain.Offered, "", offering.Version+1, 101
	if err := store.SaveImage(ctx, offering, offered, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	queued := offered
	queued.State, queued.Version, queued.StartBy = domain.Queued, offered.Version+1, now.Add(time.Minute)
	if err := store.SaveImage(ctx, offered, queued, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	charging := queued
	charging.State, charging.Version = domain.Charging, queued.Version+1
	charging.Purchase = domain.ImageOperation{RequestID: "order_yn_retry-cleanup", Attempt: 1}
	charging.Quote = domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124}
	if err := store.SaveImage(ctx, queued, charging, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	declined := charging
	declined.State, declined.Version, declined.Prompt = domain.Declined, charging.Version+1, ""
	declined.Purchase.Rejection = "permission_denied"
	if err := store.SaveImage(ctx, charging, declined, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	retry := order
	retry.ID = "another-generated-id"
	replayed, err := store.CreateImage(ctx, retry)
	if err != nil || replayed.ID != order.ID || replayed.Prompt != "" || replayed.State != domain.Declined {
		t.Fatalf("retried webhook after cleanup = (%+v, %v)", replayed, err)
	}
}

func TestImageOrderJPEGIntegrityAndClose(t *testing.T) {
	ctx := context.Background()
	store := openImageTestStore(t, ":memory:")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	order := imageTestOrder("order-jpeg", 1, 2101, now)
	order.State = domain.Generating
	order.Orientation = domain.Landscape
	order.GenerateBy = now.Add(time.Minute)
	if _, err := store.CreateImage(ctx, order); err != nil {
		t.Fatal(err)
	}
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	next := order
	next.State = domain.Ready
	next.Version++
	next.JPEG = jpeg
	next.PreparedBy = "worker-1"
	next.DeliverBy = now.Add(time.Minute)
	next.NextAt = now
	if err := store.SaveImage(ctx, order, next, func() time.Time { return now }); err != nil {
		t.Fatalf("save JPEG = %v", err)
	}
	meta, err := store.ImageByID(ctx, order.BotID, order.ID)
	if err != nil || meta.JPEG != nil {
		t.Fatalf("metadata exposed JPEG: (%+v, %v)", meta, err)
	}
	loaded, err := store.NextImage(ctx, order.BotID, now)
	if err != nil || !bytes.Equal(loaded.JPEG, jpeg) {
		t.Fatalf("verified JPEG = (%+v, %v)", loaded, err)
	}
	busy := loaded
	busy.State = domain.Sending
	busy.Version++
	busy.Owner = "owner-1"
	busy.LeaseUntil = now.Add(time.Second)
	busy.NextAt = busy.LeaseUntil
	if err := store.SaveImage(ctx, loaded, busy, func() time.Time { return now }); err != nil {
		t.Fatalf("save delivery lease = %v", err)
	}
	got, err := store.NextImage(ctx, order.BotID, now.Add(2*time.Second))
	if err != nil || !bytes.Equal(got.JPEG, jpeg) {
		t.Fatalf("same JPEG should be retained after lease expiry: (%+v, %v)", got, err)
	}
	unknown := got
	unknown.State, unknown.RetryBy = domain.DeliveryUnknown, now.Add(domain.DeliveryWindow)
	unknown.Version++
	unknown.NextAt = unknown.RetryBy
	unknown.Owner, unknown.LeaseUntil = "", time.Time{}
	if err := store.SaveImage(ctx, got, unknown, func() time.Time { return now.Add(2 * time.Second) }); err != nil {
		t.Fatal(err)
	}
	closing := unknown
	closing.State, closing.Prompt, closing.JPEG = domain.RefundDue, "", nil
	closing.Version++
	if err := store.SaveImage(ctx, unknown, closing, func() time.Time { return unknown.RetryBy }); err != nil {
		t.Fatalf("close unconfirmed delivery: %v", err)
	}
	var cleared int
	var preparedBy string
	if err := store.db.QueryRowContext(ctx, `SELECT CAST(jpeg IS NULL AND jpeg_sha256 IS NULL AS INTEGER),prepared_by FROM image_orders WHERE id=?`, order.ID).Scan(&cleared, &preparedBy); err != nil || cleared != 1 || preparedBy != "" {
		t.Fatalf("closed image retained data: null=%d worker=%q err=%v", cleared, preparedBy, err)
	}
}

func TestImageOrderActiveSelectionAndRefundAttempts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "image-orders.db")
	firstStore := openImageTestStore(t, path)
	secondStore := openImageTestStore(t, path)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	first := imageTestOrder("offered-a", 4, 2401, now)
	first.State = domain.Offered
	second := imageTestOrder("offered-b", 4, 2401, now)
	second.UpdateID++
	second.SourceID++
	second.State = domain.Offered
	if _, err := firstStore.CreateImage(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := firstStore.CreateImage(ctx, second); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i, store := range []*Store{firstStore, secondStore} {
		wg.Add(1)
		previous := first
		if i == 1 {
			previous = second
		}
		go func(s *Store, old domain.ImageOrder) {
			defer wg.Done()
			<-start
			next := old
			next.State = domain.Queued
			next.Version++
			next.StartBy = now.Add(time.Minute)
			results <- s.SaveImage(ctx, old, next, func() time.Time { return now })
		}(store, previous)
	}
	close(start)
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, app.ErrActiveOrder) {
			conflicts++
		} else {
			t.Fatalf("concurrent selection error = %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("concurrent selection = success %d, conflict %d", successes, conflicts)
	}

	paid := imageTestOrder("paid-refund", 5, 2501, now)
	paid.State = domain.Paid
	paid.StartBy = now.Add(time.Minute)
	paid.Quote = domain.ImageQuote{Rate: "0.5", Amount: 24876, Fee: 124}
	paid.Purchase = domain.ImageOperation{RequestID: "order_yn_paid-refund", OperationID: 31, Attempt: 1}
	if _, err := firstStore.CreateImage(ctx, paid); err != nil {
		t.Fatal(err)
	}
	due := paid
	due.State = domain.RefundDue
	due.Version++
	if err := firstStore.SaveImage(ctx, paid, due, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	refunding := due
	refunding.State = domain.Refunding
	refunding.Version++
	refunding.Refund = domain.ImageOperation{RequestID: "yn_refund_31_1", Attempt: 1}
	if err := firstStore.SaveImage(ctx, due, refunding, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	rejected := refunding
	rejected.State = domain.RefundDue
	rejected.Version++
	rejected.Refund.Rejection = "insufficient_funds"
	if err := firstStore.SaveImage(ctx, refunding, rejected, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	paused, err := firstStore.ImagePaymentsPaused(ctx, paid.BotID)
	if err != nil || !paused {
		t.Fatalf("payments pause = (%v, %v)", paused, err)
	}
	secondAttempt := rejected
	secondAttempt.State = domain.Refunding
	secondAttempt.Version++
	secondAttempt.Refund = domain.ImageOperation{RequestID: "yn_refund_31_2", Attempt: 2}
	if err := firstStore.SaveImage(ctx, rejected, secondAttempt, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	unknown := secondAttempt
	unknown.State = domain.RefundUnknown
	unknown.Version++
	if err := firstStore.SaveImage(ctx, secondAttempt, unknown, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	refunded := unknown
	refunded.State = domain.Refunded
	refunded.Version++
	refunded.Refund.RequestID = ""
	refunded.Refund.OperationID = 32
	if err := firstStore.SaveImage(ctx, unknown, refunded, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	paused, err = firstStore.ImagePaymentsPaused(ctx, paid.BotID)
	if err != nil || paused {
		t.Fatalf("payments pause after refund = (%v, %v)", paused, err)
	}
	var operationCount, confirmedCount int
	if err := firstStore.db.QueryRowContext(ctx, `SELECT count(*),sum(CASE WHEN status='confirmed' THEN 1 ELSE 0 END) FROM image_order_operations WHERE order_id=?`, paid.ID).Scan(&operationCount, &confirmedCount); err != nil || operationCount != 3 || confirmedCount != 2 {
		t.Fatalf("ledger operation rows = (%d, %d, %v)", operationCount, confirmedCount, err)
	}
	var requestID string
	var originalOperationID int64
	if err := firstStore.db.QueryRowContext(ctx, `SELECT request_id,original_operation_id FROM image_order_operations WHERE order_id=? AND purpose='refund' AND status='confirmed'`, paid.ID).Scan(&requestID, &originalOperationID); err != nil || requestID != "yn_refund_31_2" || originalOperationID != paid.Purchase.OperationID {
		t.Fatalf("recovered refund link = (%q, %d, %v)", requestID, originalOperationID, err)
	}
}

func openImageTestStore(t *testing.T, path string) *Store {
	t.Helper()
	db, err := sql.Open("turso", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	store := newStore(db)
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := store.migrate(ctx); err != nil {
		t.Fatalf("run SQLite migrations: %v", err)
	}
	return store
}

func imageTestOrder(id string, botID, authorID int64, now time.Time) domain.ImageOrder {
	return domain.ImageOrder{
		ID: id, BotID: botID, AuthorID: authorID, UpdateID: int64(len(id)) + 1000, SourceID: 99,
		Key: domain.ConversationKey{ChatID: -100, ThreadID: 2}, State: domain.Draft, Version: 1,
		Prompt: "test prompt", CreatedAt: now, ChooseBy: now.Add(time.Minute), NextAt: now,
	}
}

func TestImageProposalOwnsTurnAndCommitsOnce(t *testing.T) {
	ctx := t.Context()
	store := openImageTestStore(t, ":memory:")
	draft := imageTestOrder("tool-order", 11, 55, time.Now())
	in := domain.Incoming{UpdateID: draft.UpdateID, Key: draft.Key, MessageID: draft.SourceID, Author: &domain.Author{ID: 55}, Kind: domain.MessageText, Text: "нарисуй себя", AllowProposals: true}
	stale := beginClaimed(t, ctx, store, in)
	if _, err := store.db.Exec("UPDATE conversations SET lease_until=0"); err != nil {
		t.Fatal(err)
	}
	claim := beginClaimed(t, ctx, store, in)
	if _, err := store.CommitImageProposal(ctx, stale, draft); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale claim: %v", err)
	}
	if _, err := store.CommitImageProposal(ctx, claim, draft); err != nil {
		t.Fatal(err)
	}
	duplicate, err := store.Begin(ctx, in, app.ConversationLeaseDuration)
	if err != nil || duplicate.Status != app.BeginDelegated {
		t.Fatalf("duplicate: %+v %v", duplicate, err)
	}
	var orders, receipts, messages, updates int
	if err := store.db.QueryRow(`SELECT (SELECT count(*) FROM image_orders),(SELECT count(*) FROM tool_receipts),
 (SELECT count(*) FROM conversation_messages),(SELECT count(*) FROM processed_updates)`).Scan(&orders, &receipts, &messages, &updates); err != nil || orders != 1 || receipts != 1 || messages != 0 || updates != 0 {
		t.Fatalf("orders %d receipts %d messages %d updates %d: %v", orders, receipts, messages, updates, err)
	}
	in.MessageID++
	in.UpdateID++
	beginClaimed(t, ctx, store, in)
}

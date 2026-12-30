package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const imageOrderColumns = `id,bot_id,author_id,update_id,source_id,chat_id,thread_id,card_id,delivery_id,
 state,prompt,orientation,quote_rate,quote_amount,quote_fee,provider_id,
 purchase_request_id,purchase_operation_id,purchase_attempt,purchase_rejection,
 refund_request_id,refund_operation_id,refund_attempt,refund_rejection,
 created_at,choose_by,start_by,generate_by,deliver_by,retry_by,next_at,lease_until,
 owner,version,retries,failure,prepared_by,invoice_expires_at,invoice_id,invoice_payer_id,
 COALESCE(public_number,'')`

type imageScanner interface{ Scan(...any) error }

func (s *Store) CreateImage(ctx context.Context, order domain.ImageOrder) (domain.ImageOrder, error) {
	if s == nil || s.db == nil || !validImageOrder(order) {
		return domain.ImageOrder{}, app.ErrInvalidOrder
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	defer func() { _ = tx.Rollback() }()
	created, err := createImageTx(ctx, tx, order)
	if err != nil {
		return domain.ImageOrder{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	return created, nil
}

func (s *Store) CommitImageProposal(ctx context.Context, claim app.Claim, order domain.ImageOrder) (domain.ImageOrder, error) {
	in := claim.Incoming
	if !validClaim(claim) || !in.AllowProposals || in.Author == nil || in.Author.ID != order.AuthorID || in.Key != order.Key || in.MessageID != order.SourceID || in.UpdateID != order.UpdateID || order.State != domain.Draft || !validImageOrder(order) {
		return domain.ImageOrder{}, app.ErrInvalidOrder
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	defer func() { _ = tx.Rollback() }()
	if err := touchConversation(ctx, tx, in.Key); err != nil {
		return domain.ImageOrder{}, err
	}
	conversation, err := loadConversation(ctx, tx, in.Key)
	if err != nil {
		return domain.ImageOrder{}, err
	}
	update, err := loadUpdate(ctx, tx, in.UpdateID)
	if err != nil {
		return domain.ImageOrder{}, safeQueryError(ctx, err)
	}
	if !claimOwns(conversation, update, claim) {
		return domain.ImageOrder{}, ErrLeaseLost
	}
	created, err := createImageTx(ctx, tx, order)
	if err != nil {
		return domain.ImageOrder{}, err
	}
	if err = finishTool(ctx, tx, claim, app.ImageToolName, created.ID); err != nil {
		return domain.ImageOrder{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	return created, nil
}

func createImageTx(ctx context.Context, tx *transaction, order domain.ImageOrder) (domain.ImageOrder, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO image_orders (
 id,bot_id,author_id,update_id,source_id,chat_id,thread_id,card_id,delivery_id,state,
 prompt,orientation,quote_rate,quote_amount,quote_fee,provider_id,
 purchase_request_id,purchase_operation_id,purchase_attempt,purchase_rejection,
 refund_request_id,refund_operation_id,refund_attempt,refund_rejection,
 created_at,choose_by,start_by,generate_by,deliver_by,retry_by,next_at,lease_until,
 owner,version,retries,failure,jpeg,jpeg_sha256,prepared_by,public_number
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NULL,NULL,?,NULLIF(?,'')) ON CONFLICT DO NOTHING`,
		order.ID, order.BotID, order.AuthorID, order.UpdateID, order.SourceID,
		order.Key.ChatID, order.Key.ThreadID, order.CardID, order.DeliveryID, string(order.State),
		order.Prompt, string(order.Orientation), order.Quote.Rate, int64(order.Quote.Amount), int64(order.Quote.Fee), order.ProviderID,
		order.Purchase.RequestID, order.Purchase.OperationID, order.Purchase.Attempt, order.Purchase.Rejection,
		order.Refund.RequestID, order.Refund.OperationID, order.Refund.Attempt, order.Refund.Rejection,
		imageMicros(order.CreatedAt), imageMicros(order.ChooseBy), imageMicros(order.StartBy), imageMicros(order.GenerateBy),
		imageMicros(order.DeliverBy), imageMicros(order.RetryBy), imageMicros(order.NextAt), imageMicros(order.LeaseUntil),
		order.Owner, order.Version, order.Retries, order.Failure, order.PreparedBy, order.PublicNumber)
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	if inserted == 0 {
		for _, query := range []struct {
			sql  string
			args []any
		}{
			{`SELECT ` + imageOrderColumns + ` FROM image_orders WHERE bot_id=? AND update_id=?`, []any{order.BotID, order.UpdateID}},
			{`SELECT ` + imageOrderColumns + ` FROM image_orders WHERE bot_id=? AND chat_id=? AND thread_id=? AND source_id=?`, []any{order.BotID, order.Key.ChatID, order.Key.ThreadID, order.SourceID}},
		} {
			existing, readErr := scanImageOrder(tx.QueryRowContext(ctx, query.sql, query.args...), false)
			if readErr == nil {
				if existing.AuthorID != order.AuthorID || existing.Key != order.Key || existing.SourceID != order.SourceID {
					return domain.ImageOrder{}, app.ErrOrderChanged
				}
				return existing, nil
			}
			if !errors.Is(readErr, sql.ErrNoRows) {
				return domain.ImageOrder{}, databaseError(ctx, readErr, ErrDatabaseOperation)
			}
		}
		if order.PublicNumber != "" {
			return domain.ImageOrder{}, app.ErrOrderNumberTaken
		}
		return domain.ImageOrder{}, app.ErrOrderChanged
	}
	if err := saveImageOperations(ctx, tx, order); err != nil {
		return domain.ImageOrder{}, err
	}
	return order, nil
}

func (s *Store) ImageByID(ctx context.Context, botID int64, id string) (domain.ImageOrder, error) {
	if s == nil || s.db == nil || botID <= 0 || id == "" {
		return domain.ImageOrder{}, app.ErrOrderNotFound
	}
	order, err := scanImageOrder(s.db.QueryRowContext(ctx, `SELECT `+imageOrderColumns+`
 FROM image_orders WHERE bot_id=? AND (id=? OR public_number=?)`, botID, id, id), false)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ImageOrder{}, app.ErrOrderNotFound
	}
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	return order, nil
}

func (s *Store) NextImage(ctx context.Context, botID int64, now time.Time) (domain.ImageOrder, error) {
	if s == nil || s.db == nil || botID <= 0 {
		return domain.ImageOrder{}, app.ErrOrderNotFound
	}
	order, err := scanImageOrder(s.db.QueryRowContext(ctx, `SELECT `+imageOrderColumns+`,jpeg,jpeg_sha256
 FROM image_orders
 WHERE bot_id=? AND state NOT IN ('refunded','sent','declined','canceled','expired')
   AND (next_at<=? OR (state<>'offering' AND lease_until>0 AND lease_until<=?))
 ORDER BY (state='charging' AND invoice_id>0), CASE state
   WHEN 'charge_unknown' THEN 0 WHEN 'charging' THEN 1
   WHEN 'refund_unknown' THEN 2 WHEN 'refunding' THEN 3 WHEN 'refund_due' THEN 4
   WHEN 'delivery_unknown' THEN 5 WHEN 'sending' THEN 6
   WHEN 'ready' THEN 7 WHEN 'generating' THEN 8 WHEN 'paid' THEN 9
   WHEN 'queued' THEN 10 ELSE 11 END,
   next_at,created_at,id LIMIT 1`, botID, imageMicros(now), imageMicros(now)), true)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ImageOrder{}, app.ErrOrderNotFound
	}
	if err != nil {
		return domain.ImageOrder{}, databaseError(ctx, err, ErrDatabaseOperation)
	}
	return order, nil
}

func (s *Store) SaveImage(ctx context.Context, previous, next domain.ImageOrder, clock func() time.Time) error {
	if s == nil || s.db == nil || clock == nil || next.ID != previous.ID || next.BotID != previous.BotID || next.AuthorID != previous.AuthorID || next.Key != previous.Key || next.UpdateID != previous.UpdateID || next.Version != previous.Version+1 || next.Version <= 1 || !validImageOrder(next) {
		return app.ErrOrderChanged
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return databaseError(ctx, err, ErrDatabaseOperation)
	}
	defer func() { _ = tx.Rollback() }()
	// This first write acquires SQLite's write lock before reading current state or time.
	if _, err := tx.ExecContext(ctx, `UPDATE image_orders SET version=version WHERE bot_id=? AND id=?`, previous.BotID, previous.ID); err != nil {
		return databaseError(ctx, err, ErrDatabaseOperation)
	}
	current, err := scanImageOrder(tx.QueryRowContext(ctx, `SELECT `+imageOrderColumns+` FROM image_orders WHERE bot_id=? AND id=?`, previous.BotID, previous.ID), false)
	if errors.Is(err, sql.ErrNoRows) {
		return app.ErrOrderNotFound
	}
	if err != nil {
		return databaseError(ctx, err, ErrDatabaseOperation)
	}
	if current.Version != previous.Version || current.State != previous.State || current.Owner != previous.Owner {
		return app.ErrOrderChanged
	}
	now := clock().UTC()
	if previous.State != next.State && !current.CanMove(next.State, now) {
		return app.ErrOrderChanged
	}
	if len(next.JPEG) > domain.MaxJPEGBytes {
		return app.ErrInvalidOrder
	}
	result, err := tx.ExecContext(ctx, `UPDATE image_orders SET
 card_id=?,delivery_id=?,state=?,prompt=?,orientation=?,quote_rate=?,quote_amount=?,quote_fee=?,provider_id=?,
 purchase_request_id=?,purchase_operation_id=?,purchase_attempt=?,purchase_rejection=?,
 refund_request_id=?,refund_operation_id=?,refund_attempt=?,refund_rejection=?,
 created_at=?,choose_by=?,start_by=?,generate_by=?,deliver_by=?,retry_by=?,next_at=?,lease_until=?,
 owner=?,version=?,retries=?,failure=?,prepared_by=?,invoice_expires_at=?,invoice_id=?,invoice_payer_id=?
 WHERE bot_id=? AND id=? AND version=? AND state=? AND owner=?`,
		next.CardID, next.DeliveryID, string(next.State), next.Prompt, string(next.Orientation), next.Quote.Rate,
		int64(next.Quote.Amount), int64(next.Quote.Fee), next.ProviderID,
		next.Purchase.RequestID, next.Purchase.OperationID, next.Purchase.Attempt, next.Purchase.Rejection,
		next.Refund.RequestID, next.Refund.OperationID, next.Refund.Attempt, next.Refund.Rejection,
		imageMicros(next.CreatedAt), imageMicros(next.ChooseBy), imageMicros(next.StartBy), imageMicros(next.GenerateBy),
		imageMicros(next.DeliverBy), imageMicros(next.RetryBy), imageMicros(next.NextAt), imageMicros(next.LeaseUntil),
		next.Owner, next.Version, next.Retries, next.Failure, next.PreparedBy,
		imageMicros(next.Invoice.ExpiresAt), next.Invoice.ID, next.Invoice.PayerID,
		previous.BotID, previous.ID, previous.Version, string(previous.State), previous.Owner)
	if err != nil {
		return mapImageUpdateError(ctx, tx, next, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return databaseError(ctx, err, ErrDatabaseOperation)
	}
	if rows != 1 {
		return app.ErrOrderChanged
	}
	return s.saveImageDataAndOperations(ctx, tx, next)
}

func (s *Store) saveImageDataAndOperations(ctx context.Context, tx *transaction, next domain.ImageOrder) error {
	closing := next.State.Final() || next.State == domain.RefundDue
	if closing {
		if _, err := tx.ExecContext(ctx, `UPDATE image_orders SET jpeg=NULL,jpeg_sha256=NULL,prepared_by='' WHERE bot_id=? AND id=?`, next.BotID, next.ID); err != nil {
			return databaseError(ctx, err, ErrDatabaseOperation)
		}
	} else if next.JPEG != nil {
		digest := sha256.Sum256(next.JPEG)
		var currentDigest []byte
		if err := tx.QueryRowContext(ctx, `SELECT jpeg_sha256 FROM image_orders WHERE bot_id=? AND id=?`, next.BotID, next.ID).Scan(&currentDigest); err != nil {
			return databaseError(ctx, err, ErrDatabaseOperation)
		}
		if len(currentDigest) != sha256.Size || !bytes.Equal(currentDigest, digest[:]) {
			if _, err := tx.ExecContext(ctx, `UPDATE image_orders SET jpeg=?,jpeg_sha256=? WHERE bot_id=? AND id=?`, next.JPEG, digest[:], next.BotID, next.ID); err != nil {
				return databaseError(ctx, err, ErrDatabaseOperation)
			}
		}
	}
	if err := saveImageOperations(ctx, tx, next); err != nil {
		return err
	}
	return databaseError(ctx, tx.Commit(ctx), ErrDatabaseOperation)
}

func (s *Store) ImagePaymentsPaused(ctx context.Context, botID int64) (bool, error) {
	var paused int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM image_orders WHERE bot_id=? AND (
   (state IN ('charge_unknown','paid','ready') AND failure IN ('forbidden','unauthorized'))
   OR (state IN ('refund_due','refunding','refund_unknown')
       AND (refund_rejection IN ('insufficient_funds','insufficient_reserve')
            OR failure IN ('insufficient_funds','insufficient_reserve','permission_denied','forbidden','unauthorized')))
 )
)`, botID).Scan(&paused)
	if err != nil {
		return false, databaseError(ctx, err, ErrDatabaseOperation)
	}
	return paused != 0, nil
}

func scanImageOrder(row imageScanner, includeJPEG bool) (domain.ImageOrder, error) {
	var order domain.ImageOrder
	var state, orientation string
	var botID, authorID, updateID, sourceID, chatID, threadID int64
	var cardID, deliveryID, quoteAmount, quoteFee, providerID int64
	var purchaseOperation, purchaseAttempt, refundOperation, refundAttempt int64
	var created, choose, start, generate, deliver, retry, next, lease int64
	var version, retries, invoiceExpires int64
	values := []any{
		&order.ID, &botID, &authorID, &updateID, &sourceID, &chatID, &threadID, &cardID, &deliveryID,
		&state, &order.Prompt, &orientation, &order.Quote.Rate, &quoteAmount, &quoteFee, &providerID,
		&order.Purchase.RequestID, &purchaseOperation, &purchaseAttempt, &order.Purchase.Rejection,
		&order.Refund.RequestID, &refundOperation, &refundAttempt, &order.Refund.Rejection,
		&created, &choose, &start, &generate, &deliver, &retry, &next, &lease,
		&order.Owner, &version, &retries, &order.Failure, &order.PreparedBy,
		&invoiceExpires, &order.Invoice.ID, &order.Invoice.PayerID,
		&order.PublicNumber,
	}
	var jpeg, digest []byte
	if includeJPEG {
		values = append(values, &jpeg, &digest)
	}
	if err := row.Scan(values...); err != nil {
		return domain.ImageOrder{}, err
	}
	order.BotID, order.AuthorID, order.UpdateID, order.SourceID = botID, authorID, updateID, sourceID
	order.Key = domain.ConversationKey{ChatID: chatID, ThreadID: threadID}
	order.CardID, order.DeliveryID, order.ProviderID = cardID, deliveryID, providerID
	order.State, order.Orientation = domain.ImageState(state), domain.Orientation(orientation)
	order.Quote.Amount, order.Quote.Fee = domain.BCMinor(quoteAmount), domain.BCMinor(quoteFee)
	order.Purchase.OperationID, order.Purchase.Attempt = purchaseOperation, int(purchaseAttempt)
	order.Refund.OperationID, order.Refund.Attempt = refundOperation, int(refundAttempt)
	order.CreatedAt, order.ChooseBy = imageTime(created), imageTime(choose)
	order.StartBy, order.GenerateBy, order.DeliverBy, order.RetryBy = imageTime(start), imageTime(generate), imageTime(deliver), imageTime(retry)
	order.NextAt, order.LeaseUntil = imageTime(next), imageTime(lease)
	order.Version, order.Retries = version, int(retries)
	order.Invoice.ExpiresAt = imageTime(invoiceExpires)
	if includeJPEG && len(jpeg) > 0 && len(jpeg) <= domain.MaxJPEGBytes && equalDigest(jpeg, digest) {
		order.JPEG = jpeg
	}
	return order, nil
}

func saveImageOperations(ctx context.Context, tx *transaction, order domain.ImageOrder) error {
	for _, operation := range []struct {
		purpose string
		value   domain.ImageOperation
	}{
		{purpose: "purchase", value: order.Purchase},
		{purpose: "refund", value: order.Refund},
	} {
		if operation.value.RequestID == "" && operation.value.OperationID == 0 {
			continue
		}
		attempt := operation.value.Attempt
		if attempt <= 0 && operation.value.OperationID > 0 {
			attempt = 1
		}
		if attempt <= 0 || operation.purpose == "purchase" && attempt != 1 &&
			(attempt != 2 || order.Invoice.ExpiresAt.IsZero()) {
			return app.ErrOrderChanged
		}
		originalOperationID := int64(0)
		if operation.purpose == "refund" {
			originalOperationID = order.Purchase.OperationID
			if originalOperationID <= 0 {
				return app.ErrOrderChanged
			}
			var linked int
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM image_order_operations WHERE order_id=? AND purpose='purchase' AND operation_id=? AND status='confirmed'
)`, order.ID, originalOperationID).Scan(&linked)
			if err != nil || linked == 0 {
				return app.ErrOrderChanged
			}
			if attempt > 1 {
				if _, err := tx.ExecContext(ctx, `UPDATE image_order_operations SET status='superseded'
 WHERE order_id=? AND purpose='refund' AND status='rejected' AND attempt<?`, order.ID, attempt); err != nil {
					return databaseError(ctx, err, ErrDatabaseOperation)
				}
			}
		}
		var requestID any
		if operation.value.RequestID != "" {
			requestID = operation.value.RequestID
		}
		var operationID any
		if operation.value.OperationID > 0 {
			operationID = operation.value.OperationID
		}
		rejection := operation.value.Rejection
		var status string
		switch {
		case operation.value.OperationID > 0:
			status, rejection = "confirmed", ""
		case rejection != "":
			status = "rejected"
		case order.State == domain.ChargeUnknown && operation.purpose == "purchase" || order.State == domain.RefundUnknown && operation.purpose == "refund":
			status = "unknown"
		default:
			status = "pending"
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO image_order_operations (
 order_id,bot_id,purpose,attempt,request_id,operation_id,original_operation_id,
 rate,amount_minor,fee_minor,total_minor,status,rejection,updated_at
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(order_id,purpose,attempt) DO UPDATE SET
 request_id=COALESCE(excluded.request_id,image_order_operations.request_id),
 operation_id=excluded.operation_id,status=excluded.status,
 rate=excluded.rate,fee_minor=excluded.fee_minor,total_minor=excluded.total_minor,
 rejection=excluded.rejection,updated_at=excluded.updated_at
 WHERE (excluded.request_id IS NULL OR image_order_operations.request_id IS excluded.request_id)
   AND image_order_operations.original_operation_id=excluded.original_operation_id
   AND (image_order_operations.operation_id IS NULL OR image_order_operations.operation_id=excluded.operation_id)`,
			order.ID, order.BotID, operation.purpose, attempt, requestID, operationID, originalOperationID,
			order.Quote.Rate, int64(order.Quote.Amount), int64(order.Quote.Fee), int64(order.Quote.Amount+order.Quote.Fee),
			status, rejection, imageMicros(order.NextAt))
		if err != nil {
			return databaseError(ctx, err, ErrDatabaseOperation)
		}
		var changed int64
		if err := tx.QueryRowContext(ctx, `SELECT changes()`).Scan(&changed); err != nil {
			return databaseError(ctx, err, ErrDatabaseOperation)
		}
		if changed != 1 {
			return app.ErrOrderChanged
		}
	}
	return nil
}

func mapImageUpdateError(ctx context.Context, tx *transaction, order domain.ImageOrder, cause error) error {
	if isQueuedImageState(order.State) {
		var active int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM image_orders WHERE bot_id=? AND author_id=? AND id<>? AND state IN
 ('queued','charging','charge_unknown','paid','generating','ready','sending','delivery_unknown','refund_due','refunding','refund_unknown') LIMIT 1`, order.BotID, order.AuthorID, order.ID).Scan(&active)
		if err == nil {
			return app.ErrActiveOrder
		}
	}
	return databaseError(ctx, cause, ErrDatabaseOperation)
}

func validImageOrder(order domain.ImageOrder) bool {
	if order.ID == "" || len(order.ID) > 128 || order.BotID <= 0 || order.AuthorID <= 0 || order.UpdateID <= 0 || order.SourceID <= 0 || order.Key.ChatID == 0 || order.Key.ThreadID < 0 || order.CardID < 0 || order.DeliveryID < 0 || order.State == "" || order.Version <= 0 || order.CreatedAt.IsZero() || order.ChooseBy.IsZero() || order.NextAt.IsZero() || order.Retries < 0 || order.Quote.Amount < 0 || order.Quote.Fee < 0 || order.Purchase.Attempt < 0 || order.Refund.Attempt < 0 || order.Purchase.OperationID < 0 || order.Refund.OperationID < 0 {
		return false
	}
	if order.Orientation != "" && order.Orientation != domain.Landscape && order.Orientation != domain.Portrait {
		return false
	}
	if order.Purchase.RequestID != "" && order.Quote.Amount+order.Quote.Fee != domain.ImagePrice &&
		(order.Invoice.ID == 0 || order.Purchase.OperationID == 0) {
		return false
	}
	return true
}

func isQueuedImageState(state domain.ImageState) bool {
	switch state {
	case domain.Queued, domain.Charging, domain.ChargeUnknown, domain.Paid, domain.Generating, domain.Ready, domain.Sending, domain.DeliveryUnknown, domain.RefundDue, domain.Refunding, domain.RefundUnknown:
		return true
	default:
		return false
	}
}

func imageMicros(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UTC().UnixMicro()
}

func imageTime(value int64) time.Time {
	if value == 0 {
		return time.Time{}
	}
	return time.UnixMicro(value).UTC()
}

func equalDigest(data, digest []byte) bool {
	want := sha256.Sum256(data)
	return bytes.Equal(digest, want[:])
}

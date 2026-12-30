package domain

import "time"

type Orientation string

const (
	Landscape        Orientation = "landscape"
	Portrait         Orientation = "portrait"
	ImageLongPixels              = 1280
	ImageShortPixels             = 720
	MaxJPEGBytes                 = 2 << 20
	ChoiceWindow                 = 10 * time.Minute
	InvoiceWindow                = 10 * time.Minute
	StartWindow                  = 2 * time.Minute
	GenerationWindow             = 120 * time.Second
	DeliveryWindow               = 10 * time.Minute
)

type ImageSpec struct{ Width, Height int }

func (v Orientation) Spec() ImageSpec {
	switch v {
	case Landscape:
		return ImageSpec{ImageLongPixels, ImageShortPixels}
	case Portrait:
		return ImageSpec{ImageShortPixels, ImageLongPixels}
	default:
		return ImageSpec{}
	}
}

type ImageState string

const (
	Draft           ImageState = "draft"
	Offering        ImageState = "offering"
	Offered         ImageState = "offered"
	Queued          ImageState = "queued"
	Charging        ImageState = "charging"
	ChargeUnknown   ImageState = "charge_unknown"
	Paid            ImageState = "paid"
	Generating      ImageState = "generating"
	Ready           ImageState = "ready"
	Sending         ImageState = "sending"
	DeliveryUnknown ImageState = "delivery_unknown"
	RefundDue       ImageState = "refund_due"
	Refunding       ImageState = "refunding"
	RefundUnknown   ImageState = "refund_unknown"
	Refunded        ImageState = "refunded"
	Sent            ImageState = "sent"
	Declined        ImageState = "declined"
	Canceled        ImageState = "canceled"
	Expired         ImageState = "expired"
)

func (s ImageState) Final() bool {
	switch s {
	case Refunded, Sent, Declined, Canceled, Expired:
		return true
	}
	return false
}

type ImageAction struct {
	ID                        string
	AuthorID, CardID, Version int64
	Key                       ConversationKey
}

// An operation keeps its original request key across ambiguous responses.
type ImageOperation struct {
	RequestID   string
	OperationID int64
	Attempt     int
	Rejection   string
}

// A one-time invoice is bound to the BOTX user resolved from the author's Telegram ID.
type ImageInvoice struct {
	ID, PayerID int64
	ExpiresAt   time.Time
}

type ImageOrder struct {
	ID                 string
	PublicNumber       string
	BotID, AuthorID    int64 // Telegram identities
	UpdateID, SourceID int64
	Key                ConversationKey
	CardID, DeliveryID int64

	Version     int64
	State       ImageState
	Prompt      string
	Orientation Orientation
	JPEG        []byte `json:"-"`

	ProviderID       int64 // BOTX bot receiving the transfer
	Quote            ImageQuote
	Purchase, Refund ImageOperation
	Invoice          ImageInvoice

	CreatedAt                      time.Time
	ChooseBy, StartBy              time.Time
	GenerateBy, DeliverBy, RetryBy time.Time
	NextAt, LeaseUntil             time.Time
	Owner                          string
	PreparedBy                     string
	Retries                        int
	Failure                        string
}

// Orders issued before short numbers keep the identifier on their original card.
func (o ImageOrder) Number() string {
	if o.PublicNumber != "" {
		return o.PublicNumber
	}
	return o.ID
}

func (o ImageOrder) AwaitingPayment() bool {
	return o.State == Charging && o.Invoice.ID > 0
}

func (o ImageOrder) Matches(a ImageAction) bool {
	return o.ID == a.ID && o.AuthorID > 0 && o.AuthorID == a.AuthorID && o.Key == a.Key && o.CardID > 0 && o.CardID == a.CardID && o.Version == a.Version
}

// CanMove checks the state and the deadline at the point of persistence.
func (o ImageOrder) CanMove(to ImageState, now time.Time) bool {
	switch o.State {
	case Draft:
		return to == Expired || to == Declined || to == Offering && now.Before(o.ChooseBy)
	case Offering:
		return to == Expired || to == Declined || to == Offered && now.Before(o.ChooseBy)
	case Offered:
		return to == Expired && !now.Before(o.ChooseBy) || (to == Queued || to == Canceled) && now.Before(o.ChooseBy)
	case Queued:
		return to == Expired && !now.Before(o.StartBy) || to == Charging && now.Before(o.StartBy)
	case Charging, ChargeUnknown:
		return to == Paid || to == Declined || to == ChargeUnknown ||
			to == Charging && o.Purchase.Rejection != ""
	case Paid:
		return to == RefundDue || to == Refunded || to == Generating && now.Before(o.StartBy)
	case Generating:
		return to == RefundDue || to == Ready && now.Before(o.GenerateBy)
	case Ready:
		return to == RefundDue || to == Refunded || to == Sending && now.Before(o.DeliveryDeadline())
	case Sending:
		return to == Sent || to == DeliveryUnknown || to == Ready || to == RefundDue
	case DeliveryUnknown:
		return to == RefundDue || to == Refunded || to == Ready && now.Before(o.RetryBy)
	case RefundDue:
		return to == Refunding || to == Refunded
	case Refunding, RefundUnknown:
		return to == Refunded || to == RefundUnknown || to == RefundDue
	}
	return false
}

func (o ImageOrder) DeliveryDeadline() time.Time {
	if !o.RetryBy.IsZero() {
		return o.RetryBy
	}
	return o.DeliverBy
}

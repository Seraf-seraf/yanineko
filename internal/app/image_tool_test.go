package app

import (
	"context"
	"errors"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type draftCapture struct {
	saved []domain.ImageOrder
}

func (c *draftCapture) CommitImageProposal(_ context.Context, _ Claim, draft domain.ImageOrder) (domain.ImageOrder, error) {
	c.saved = append(c.saved, draft)
	return draft, nil
}

func TestImageToolSavesOnlyTheSceneAndTrustedOrderFields(t *testing.T) {
	cases := []struct{ profile, scene, subjects string }{
		{"pilot", "Рыжая девушка в зелёной куртке и кот за столиком.", `["self"]`},
		{"sailor", "Моряк с бородой и кот за столиком.", `["self"]`},
		{"pilot", "Маяк в шторм.", `[]`},
	}
	for _, tc := range cases {
		in := sampleIncoming(domain.MessageText, "запрос пользователя")
		in.Author = &domain.Author{ID: 72}
		in.ProfileID = tc.profile
		in.AllowProposals = true
		capture := &draftCapture{}
		turn := turnFor(in, []Tool{ImageTool(ImageOrders{BotID: 33}, capture)})
		call := domain.ToolCall{Name: ImageToolName, Arguments: `{"scene":"` + tc.scene + `","subject_ids":` + tc.subjects + `}`}
		if err := turn.commit(t.Context(), Claim{Incoming: in}, call); err != nil {
			t.Fatal(err)
		}
		if len(capture.saved) != 1 {
			t.Fatal("expected one draft")
		}
		draft := capture.saved[0]
		if draft.Prompt != tc.scene || draft.State != domain.Draft || draft.AuthorID != 72 || draft.SourceID != in.MessageID || draft.Key != in.Key || draft.BotID != 33 {
			t.Fatalf("draft = %+v", draft)
		}
	}
}

func TestImageToolRejectsUnknownSubjectsAndExtraPaymentFields(t *testing.T) {
	capture := &draftCapture{}
	tools := []Tool{ImageTool(ImageOrders{BotID: 33}, capture)}
	in := sampleIncoming(domain.MessageText, "нарисуй")
	in.Author = &domain.Author{ID: 72}
	in.AllowProposals = true
	for _, args := range []string{`{"scene":"портрет","subject_ids":["other"]}`, `{"scene":"портрет","subject_ids":[],"author_id":899}`} {
		err := turnFor(in, tools).commit(t.Context(), Claim{Incoming: in}, domain.ToolCall{Name: ImageToolName, Arguments: args})
		if !errors.Is(err, ErrInvalidToolCall) {
			t.Fatalf("unexpected result %v", err)
		}
	}
	if len(capture.saved) != 0 {
		t.Fatal("created order from invalid input")
	}
}

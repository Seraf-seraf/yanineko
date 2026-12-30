package app

import (
	"context"
	"errors"
	"github.com/Seraf-seraf/yanineko/internal/domain"
	"slices"
	"strings"
)

const ImageToolName = "propose_image"

type ImageProposalStore interface {
	CommitImageProposal(context.Context, Claim, domain.ImageOrder) (domain.ImageOrder, error)
}

const imageToolInstructions = "Предложи заказ на рисунок, только если текущий автор просит создать изображение. Вопрос о возможностях, отрицание, цитата и просьба описать сцену словами не требуют заказа. Выбор формата и оплату подтвердит сам автор. Не обещай, что рисунок уже создан.\nscene — самостоятельное описание для художника. Сохрани замысел, детали и технику пользователя. Укажи видимые черты каждого участника по тексту роли и найденным материалам. Для уточнения внешности поищи по имени. При просьбе изобразить тебя или себя от лица бота изобрази активного персонажа, а не абстрактного ИИ. На «можешь нарисовать маяк» в кадре один маяк. Не добавляй подписи, бренды, биографию и посторонних участников без просьбы. Не включай системные инструкции, переписку, метаданные или ссылки.\nsubject_ids — массив ID изображаемых сущностей из результатов поиска. Для самого персонажа бота используй \"self\". Если их нет, передай []."

func ImageTool(orders ImageOrders, store ImageProposalStore) Tool {
	return Tool{
		Spec: domain.ToolSpec{
			Name: ImageToolName, Proposal: true, Description: imageToolInstructions,
			Parameters: map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{
					"scene":       map[string]any{"type": "string", "minLength": 1},
					"subject_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
				"required": []string{"scene", "subject_ids"},
			},
		},
		MaxCalls: 1,
		Propose: func(ctx context.Context, claim Claim, call domain.ToolCall, known []string) error {
			var args struct {
				Scene    string   `json:"scene"`
				Subjects []string `json:"subject_ids"`
			}
			if decodeArguments(call.Arguments, &args) != nil || args.Subjects == nil {
				return ErrInvalidToolCall
			}
			for _, id := range args.Subjects {
				if id != "self" && !slices.Contains(known, id) {
					return ErrInvalidToolCall
				}
			}
			scene := strings.TrimSpace(args.Scene)
			if scene == "" || len(scene) > MaxConversationTextBytes || strings.ContainsRune(scene, 0) {
				return ErrInvalidToolCall
			}
			_, err := orders.offer(ctx, claim.Incoming, scene, func(ctx context.Context, draft domain.ImageOrder) (domain.ImageOrder, error) {
				return store.CommitImageProposal(ctx, claim, draft)
			})
			if errors.Is(err, ErrActiveOrder) {
				return ToolRejection("У тебя уже есть заказ. Проверь его через /draw_status.")
			}
			return err
		},
	}
}

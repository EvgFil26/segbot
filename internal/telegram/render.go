package telegram

import (
	"github.com/google/uuid"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/telegram/api"
)

// Renderer отдаёт notifier тексты и клавиатуру, чтобы все тексты оставались в этом пакете.
type Renderer struct{}

// Processing — «Обрабатываю…».
func (Renderer) Processing() string { return textProcessing }

// Result — подпись к картинке с подсчётом.
func (Renderer) Result(c []*segv1.ConceptResult) string { return textResult(c) }

// NothingFound — пустой результат.
func (Renderer) NothingFound(prompt string, c []*segv1.ConceptResult) string {
	return textNothingFound(prompt, c)
}

// Failed — ошибка обработки.
func (Renderer) Failed() string { return textFailed }

// Keyboard — кнопки под результатом.
func (Renderer) Keyboard(id uuid.UUID) *api.InlineKeyboardMarkup { return Keyboard(id) }

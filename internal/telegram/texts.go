package telegram

import (
	"fmt"
	"strings"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
)

// Все тексты для пользователя — только здесь. На «ты», коротко.

const (
	textHelpExamples = `Как пользоваться:
1. Пришли фото (можно файлом, без сжатия).
2. В подписи напиши, что выделить: «машины», «люди и собаки», «красная кружка».
3. Получишь картинку с масками и подсчёт. Кнопка «Вырезать в PNG» даст объекты на прозрачном фоне.

Лучше работают короткие запросы: одно-два слова на объект, до %d объектов за раз.
Форматы: JPEG, PNG, WebP, до 20 МБ.`

	textAskPrompt      = "Что выделить на фото? Напиши одним сообщением, например «машины» или «люди и собаки»."
	textPhotoFirst     = "Сначала пришли фото, потом напиши, что на нём выделить."
	textCancelled      = "Отменено."
	textOnlyPhotos     = "Пока умею работать только с фото."
	textFileTooBig     = "Файл слишком большой, пришли до 20 МБ."
	textBusy           = "Подожди, ещё обрабатываю прошлое фото."
	textBlocked        = "Доступ к боту ограничен."
	textTryAgain       = "Что-то пошло не так, попробуй ещё раз."
	textQueuedFirst    = "В очереди…"
	textProcessing     = "Обрабатываю…"
	textFailed         = "Не получилось обработать фото. Квота не списана, попробуй ещё раз."
	textNothingToCut   = "Нечего вырезать"
	textPhotoExpired   = "Фото уже удалено, пришли его заново."
	textNotYourJob     = "Это не твой запрос"
	textCutoutCaption  = "Вырезанные объекты на прозрачном фоне."
	buttonCutout       = "Вырезать в PNG"
	buttonAnotherQuery = "Другой запрос"
)

func textStart(left int) string {
	return fmt.Sprintf("Пришли фото и подпиши, что на нём выделить: «машины», «люди и собаки», «красная кружка». "+
		"Я найду все такие объекты, посчитаю их и верну картинку с масками.\n\nБесплатно — %s сегодня.",
		plural(left, "фото", "фото", "фото"))
}

func textHelp(maxConcepts int) string { return fmt.Sprintf(textHelpExamples, maxConcepts) }

func textPromptLength(maxLen int) string {
	return fmt.Sprintf("Запрос должен быть от 1 до %d символов. Напиши короче: что выделить на фото.", maxLen)
}

func textQuota(quota int) string {
	return fmt.Sprintf("Бесплатные %d фото на сегодня закончились. Приходи завтра.", quota)
}

func textQueued(before int) string {
	if before <= 0 {
		return textQueuedFirst
	}
	return fmt.Sprintf("В очереди, перед тобой %d.", before)
}

// textResult — подпись к картинке: «Нашёл 6 объектов:» и строки по концептам.
func textResult(concepts []*segv1.ConceptResult) string {
	total := 0
	for _, c := range concepts {
		total += int(c.GetCount())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Нашёл %s:", plural(total, "объект", "объекта", "объектов"))
	for _, c := range concepts {
		label := c.GetLabelRu()
		if label == "" {
			label = c.GetTextEn()
		}
		if label != c.GetTextEn() {
			fmt.Fprintf(&b, "\n• %s (%s) — %d", label, c.GetTextEn(), c.GetCount())
		} else {
			fmt.Fprintf(&b, "\n• %s — %d", label, c.GetCount())
		}
	}
	return b.String()
}

// textNothingFound — пустой результат, с тем, как бот понял запрос.
func textNothingFound(prompt string, concepts []*segv1.ConceptResult) string {
	understood := make([]string, 0, len(concepts))
	for _, c := range concepts {
		understood = append(understood, c.GetTextEn())
	}
	return fmt.Sprintf("Ничего не нашёл по запросу «%s» (понял как: %s). "+
		"Попробуй проще: одно-два слова, например «кошка» или «белая машина».",
		prompt, strings.Join(understood, ", "))
}

// plural: 1 объект, 2 объекта, 5 объектов.
func plural(n int, one, few, many string) string {
	m10, m100 := n%10, n%100
	word := many
	switch {
	case m10 == 1 && m100 != 11:
		word = one
	case m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14):
		word = few
	}
	return fmt.Sprintf("%d %s", n, word)
}

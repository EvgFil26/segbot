package telegram

import (
	"testing"

	"github.com/stretchr/testify/assert"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/telegram/api"
)

func TestPlural(t *testing.T) {
	cases := map[int]string{
		0: "0 объектов", 1: "1 объект", 2: "2 объекта", 4: "4 объекта", 5: "5 объектов",
		11: "11 объектов", 12: "12 объектов", 21: "21 объект", 22: "22 объекта", 111: "111 объектов",
	}
	for n, want := range cases {
		assert.Equal(t, want, plural(n, "объект", "объекта", "объектов"))
	}
}

func TestTextResult(t *testing.T) {
	got := textResult([]*segv1.ConceptResult{
		{TextEn: "red car", LabelRu: "машины", Count: 4},
		{TextEn: "person", LabelRu: "люди", Count: 2},
		{TextEn: "dog", LabelRu: "dog", Count: 0},
	})
	assert.Equal(t, "Нашёл 6 объектов:\n• машины (red car) — 4\n• люди (person) — 2\n• dog — 0", got)
}

func TestTextNothingFound(t *testing.T) {
	got := textNothingFound("красные машины", []*segv1.ConceptResult{{TextEn: "red car"}})
	assert.Contains(t, got, "«красные машины» (понял как: red car)")
}

func TestTextQueued(t *testing.T) {
	assert.Equal(t, "В очереди…", textQueued(0))
	assert.Equal(t, "В очереди, перед тобой 3.", textQueued(3))
}

func TestPickImage(t *testing.T) {
	m := &api.Message{Photo: []api.PhotoSize{
		{FileID: "small", Width: 90, Height: 60}, {FileID: "big", Width: 1280, Height: 853}, {FileID: "mid", Width: 320, Height: 213},
	}}
	img, ok := pickImage(m)
	assert.True(t, ok)
	assert.Equal(t, "big", img.fileID)

	img, ok = pickImage(&api.Message{Document: &api.Document{FileID: "d", MimeType: "image/png"}})
	assert.True(t, ok)
	assert.Equal(t, "png", img.ext)

	_, ok = pickImage(&api.Message{Document: &api.Document{FileID: "d", MimeType: "application/pdf"}})
	assert.False(t, ok)
}

func TestShardOfStable(t *testing.T) {
	for _, uid := range []int64{1, 42, 123456789} {
		assert.Equal(t, shardOf(uid, 8), shardOf(uid, 8))
		assert.Less(t, shardOf(uid, 8), 8)
	}
}

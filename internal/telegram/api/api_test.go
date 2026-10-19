package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/EvgFil26/segbot/internal/telegram/api"
	"github.com/EvgFil26/segbot/internal/telegram/tgtest"
)

func TestClientRoundTrip(t *testing.T) {
	srv := tgtest.New()
	defer srv.Close()
	c := api.New("TOKEN", srv.URL)
	ctx := context.Background()

	me, err := c.GetMe(ctx)
	require.NoError(t, err)
	assert.Equal(t, "segbot_test_bot", me.Username)

	kb := &api.InlineKeyboardMarkup{InlineKeyboard: [][]api.InlineKeyboardButton{{{Text: "A", CallbackData: "a"}}}}
	m, err := c.SendMessage(ctx, 42, "привет", kb)
	require.NoError(t, err)
	assert.Equal(t, int64(42), m.Chat.ID)
	require.NoError(t, c.EditMessageText(ctx, 42, m.MessageID, "пока"))
	require.NoError(t, c.DeleteMessage(ctx, 42, m.MessageID))

	_, err = c.SendPhoto(ctx, 42, "overlay.jpg", []byte("jpeg"), "подпись", kb)
	require.NoError(t, err)
	photo := srv.CallsOf("sendPhoto")[0]
	assert.Equal(t, "overlay.jpg", photo.FileName)
	assert.Equal(t, []byte("jpeg"), photo.File)
	assert.Equal(t, "подпись", photo.Params["caption"])
	assert.Contains(t, photo.Params["reply_markup"], `"callback_data":"a"`)

	srv.AddFile("f1", []byte("data"))
	f, err := c.GetFile(ctx, "f1")
	require.NoError(t, err)
	data, err := c.DownloadFile(ctx, f.FilePath)
	require.NoError(t, err)
	assert.Equal(t, []byte("data"), data)

	assert.Equal(t, []string{"привет", "пока"}, srv.Texts())
}

func TestGetUpdates(t *testing.T) {
	srv := tgtest.New()
	defer srv.Close()
	c := api.New("TOKEN", srv.URL)
	srv.Push(api.Update{Message: &api.Message{Text: "/start"}})
	ups, err := c.GetUpdates(context.Background(), 0, 1)
	require.NoError(t, err)
	require.Len(t, ups, 1)
	ups, err = c.GetUpdates(context.Background(), ups[0].UpdateID+1, 0)
	require.NoError(t, err)
	assert.Empty(t, ups)
}

func TestErrors(t *testing.T) {
	srv := tgtest.New()
	defer srv.Close()
	var reported []string
	c := api.New("TOKEN", srv.URL)
	c.OnError = func(m string, _ int) { reported = append(reported, m) }

	srv.FailNext["sendMessage"] = http.StatusTooManyRequests
	_, err := c.SendMessage(context.Background(), 1, "x", nil)
	require.Error(t, err)
	assert.Equal(t, time.Second, api.RetryAfter(err))
	assert.Equal(t, []string{"sendMessage"}, reported)
	assert.NotContains(t, err.Error(), "TOKEN")

	_, err = c.GetFile(context.Background(), "missing")
	assert.Error(t, err)
}

package dialog

import "testing"

// Таблица переходов из раздела «Машина состояний диалога» SPEC.
func TestDecide(t *testing.T) {
	cases := []struct {
		state      State
		event      Event
		wantAction Action
		wantState  State
	}{
		{Idle, PhotoWithCaption, CreateJobFromNewPhoto, Idle},
		{Idle, PhotoNoCaption, SavePhotoAndAsk, AwaitingPrompt},
		{Idle, Text, AskPhotoFirst, Idle},
		{AwaitingPrompt, Text, CreateJobFromSavedPhoto, Idle},
		{AwaitingPrompt, PhotoNoCaption, SavePhotoAndAsk, AwaitingPrompt},
		{AwaitingPrompt, PhotoWithCaption, CreateJobFromNewPhoto, Idle},
		{AwaitingPrompt, TTLExpired, Nothing, Idle},
		{Idle, Cancel, ResetAndConfirm, Idle},
		{AwaitingPrompt, Cancel, ResetAndConfirm, Idle},
		{Idle, RetryButton, AskPromptForJobPhoto, AwaitingPrompt},
		{AwaitingPrompt, RetryButton, AskPromptForJobPhoto, AwaitingPrompt},
	}
	for _, c := range cases {
		a, s := Decide(c.state, c.event)
		if a != c.wantAction || s != c.wantState {
			t.Errorf("%s + %d: got (%d, %s), want (%d, %s)", c.state, c.event, a, s, c.wantAction, c.wantState)
		}
	}
}

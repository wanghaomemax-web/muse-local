package muse

import "testing"

func TestCompletedCommentaryKeepsWaitingForMedia(t *testing.T) {
	for _, payload := range []map[string]any{
		{"status": "completed", "metadata": map[string]any{"message_kind": "commentary"}},
		{"status": "completed", "recipient": "commentary"},
	} {
		active, completed := mediaLifecycle(payload)
		if !active || completed {
			t.Fatal("completed progress message ended the media turn")
		}
	}
	active, completed := mediaLifecycle(map[string]any{"status": "completed"})
	if active || !completed {
		t.Fatal("final assistant completion was lost")
	}
}

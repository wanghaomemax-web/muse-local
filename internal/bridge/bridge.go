package bridge

import (
	"context"

	"github.com/CoolkHz/muse-protocol-go/muse"
)

// Backend provides authenticated, serialized access to the Muse account pool.
type Backend interface {
	Chat(context.Context, string, []muse.RefImage, func(string)) (*muse.ChatResult, error)
	Generate(context.Context, muse.GenRequest) ([]muse.Media, error)
}

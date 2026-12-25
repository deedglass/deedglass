package slack

import (
	"fmt"

	"github.com/deedglass/deedglass/internal/connector"
)

// Tool names (unqualified).
const (
	ToolListChannels = "list_channels"
	ToolReadChannel  = "read_channel"
	ToolPostMessage  = "post_message"
	ToolAddReaction  = "add_reaction"
)

// L1 sentences: set on the two writes, so the Witness runs NativeReadBack.
const (
	L1PostMessage = "Slack shows the message in that channel with the same text and this action's id in its metadata."
	L1AddReaction = "Slack lists the reaction on that message by this bot."
)

// Limits of the tools.
const (
	MaxText        = 4000    // characters in a post
	MaxReadText    = 4 << 10 // bytes of each message's text read_channel returns
	MaxListed      = 200     // channels list_channels returns
	channelPattern = `^(#?[a-z0-9][a-z0-9._-]{0,79}|[CG][A-Z0-9]{6,20})$`
	tsPattern      = `^[0-9]{10}\.[0-9]{6}$`
	emojiPattern   = `^:?[a-z0-9_+'-]{1,80}(::skin-tone-[2-6])?:?$`
)

func channelSchema() connector.PropSchema {
	return connector.PropSchema{
		Type:        "string",
		Pattern:     channelPattern,
		MaxLength:   81,
		Description: "#name, name, or a channel id (C… or G…).",
	}
}

func toolSpecs(maxRead int) []connector.ToolSpec {
	return []connector.ToolSpec{
		{Name: ToolListChannels, Description: "List the public and private channels the bot is in (at most 200).",
			InputSchema: connector.ToolObjectSchema(nil, false, struct{}{}),
			SideEffect:  connector.SideEffectRead, Idempotent: true},
		{Name: ToolReadChannel, Description: "Read recent messages of an allowed channel: ts, user, text (up to 4 KiB each) and thread_ts.",
			InputSchema: connector.ToolObjectSchema([]string{"channel"}, true, struct {
				Channel connector.PropSchema `json:"channel"`
				Limit   connector.PropSchema `json:"limit"`
			}{
				Channel: channelSchema(),
				Limit: connector.PropSchema{
					Type:        "integer",
					Minimum:     1,
					Maximum:     maxRead,
					Description: fmt.Sprintf("How many recent messages, at most %d.", maxRead),
				},
			}), SideEffect: connector.SideEffectRead, Idempotent: true},
		{Name: ToolPostMessage, Description: "Post a message as the bot in an allowed channel, optionally in a thread. Links are not unfurled.",
			InputSchema: connector.ToolObjectSchema([]string{"channel", "text"}, true, struct {
				Channel  connector.PropSchema `json:"channel"`
				Text     connector.PropSchema `json:"text"`
				ThreadTS connector.PropSchema `json:"thread_ts"`
			}{
				Channel: channelSchema(),
				Text: connector.PropSchema{
					Type:        "string",
					MaxLength:   MaxText,
					Description: "Slack mrkdwn, at most 4,000 characters.",
				},
				ThreadTS: connector.PropSchema{
					Type:        "string",
					Pattern:     tsPattern,
					Description: "Reply in this thread (the parent message's ts).",
				},
			}), SideEffect: connector.SideEffectWrite, L1: L1PostMessage},
		{Name: ToolAddReaction, Description: "Add an emoji reaction as the bot to a message in an allowed channel. A reaction already there counts as done.",
			InputSchema: connector.ToolObjectSchema([]string{"channel", "timestamp", "name"}, true, struct {
				Channel   connector.PropSchema `json:"channel"`
				Timestamp connector.PropSchema `json:"timestamp"`
				Name      connector.PropSchema `json:"name"`
			}{
				Channel: channelSchema(),
				Timestamp: connector.PropSchema{
					Type:        "string",
					Pattern:     tsPattern,
					Description: "The message's ts.",
				},
				Name: connector.PropSchema{
					Type:        "string",
					Pattern:     emojiPattern,
					MaxLength:   100,
					Description: "The emoji name, like eyes or white_check_mark.",
				},
			}), SideEffect: connector.SideEffectWrite, Idempotent: true, L1: L1AddReaction},
	}
}

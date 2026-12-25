package gmail

import (
	"fmt"

	"github.com/deedglass/deedglass/internal/connector"
)

// Tool names (unqualified). None of them sends.
const (
	ToolCreateDraft = "create_draft"
	ToolUpdateDraft = "update_draft"
	ToolListDrafts  = "list_drafts"
	ToolGetDraft    = "get_draft"
	ToolGetThread   = "get_thread"
)

// L1 sentences.
const (
	L1CreateDraft = "The saved draft has the same recipients, subject and body."
	L1UpdateDraft = "The updated draft has the same recipients, subject and body."
)

const patDraftID = `^[A-Za-z0-9_-]{1,128}$`

type draftProps struct {
	To        connector.PropSchema `json:"to"`
	CC        connector.PropSchema `json:"cc"`
	BCC       connector.PropSchema `json:"bcc"`
	Subject   connector.PropSchema `json:"subject"`
	BodyText  connector.PropSchema `json:"body_text"`
	BodyHTML  connector.PropSchema `json:"body_html"`
	ThreadID  connector.PropSchema `json:"thread_id"`
	InReplyTo connector.PropSchema `json:"in_reply_to"`
}

func draftProperties(maxRecipients int) draftProps {
	addrs := func(desc string, min int) connector.PropSchema {
		if min > 0 {
			desc += fmt.Sprintf(" At least %d.", min)
		}
		return connector.PropSchema{
			Type:        "array",
			Items:       &connector.PropSchema{Type: "string", MaxLength: 320},
			Description: desc + fmt.Sprintf(" At most %d recipients in all.", maxRecipients),
		}
	}
	return draftProps{
		To:        addrs(`Recipients, like "Priya <priya@acme.com>". Each entry is one address.`, 1),
		CC:        addrs("Cc recipients.", 0),
		BCC:       addrs("Bcc recipients (refused unless the connector allows Bcc).", 0),
		Subject:   connector.PropSchema{Type: "string", MaxLength: 250, Description: "One line, no line breaks."},
		BodyText:  connector.PropSchema{Type: "string", MaxLength: 262144, Description: "The plain-text body."},
		BodyHTML:  connector.PropSchema{Type: "string", MaxLength: 262144, Description: "An optional HTML body. Stored as is; Deedglass never renders it."},
		ThreadID:  connector.PropSchema{Type: "string", Pattern: patDraftID, Description: "Put the draft in this thread."},
		InReplyTo: connector.PropSchema{Type: "string", MaxLength: 998, Description: "The Message-ID this replies to, like <abc@mail.gmail.com>."},
	}
}

func toolSpecs(maxRecipients int) []connector.ToolSpec {
	draft := draftProperties(maxRecipients)
	id := connector.PropSchema{Type: "string", Pattern: patDraftID}
	return []connector.ToolSpec{
		{Name: ToolCreateDraft, Description: "Save a draft in the mailbox. It doesn't send: a person reviews and sends it from Gmail.",
			InputSchema: connector.ToolObjectSchema([]string{"to", "subject", "body_text"}, true, draft),
			SideEffect:  connector.SideEffectWrite, L1: L1CreateDraft},
		{Name: ToolUpdateDraft, Description: "Replace a draft's recipients, subject and body. It doesn't send.",
			InputSchema: connector.ToolObjectSchema([]string{"draft_id", "to", "subject", "body_text"}, true, struct {
				DraftID connector.PropSchema `json:"draft_id"`
				draftProps
			}{id, draft}),
			SideEffect: connector.SideEffectWrite, Idempotent: true, L1: L1UpdateDraft},
		{Name: ToolListDrafts, Description: "List the mailbox's draft ids (at most 25).",
			InputSchema: connector.ToolObjectSchema(nil, false, struct {
				Limit connector.PropSchema `json:"limit"`
			}{connector.PropSchema{Type: "integer", Minimum: 1, Maximum: 25}}),
			SideEffect: connector.SideEffectRead, Idempotent: true},
		{Name: ToolGetDraft, Description: "Read a draft: to, cc, subject, the plain-text body (up to 64 KiB) and the thread id.",
			InputSchema: connector.ToolObjectSchema([]string{"draft_id"}, true, struct {
				DraftID connector.PropSchema `json:"draft_id"`
			}{id}),
			SideEffect: connector.SideEffectRead, Idempotent: true},
		{Name: ToolGetThread, Description: "Read a thread: up to 20 messages, each body up to 16 KiB. Needs the gmail.readonly scope.",
			InputSchema: connector.ToolObjectSchema([]string{"thread_id"}, true, struct {
				ThreadID connector.PropSchema `json:"thread_id"`
			}{id}),
			SideEffect: connector.SideEffectRead, Idempotent: true, RequiresScope: "gmail.readonly"},
	}
}

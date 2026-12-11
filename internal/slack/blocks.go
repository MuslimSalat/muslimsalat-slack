package slack

import "unicode/utf8"

// Block is one Block Kit block or element, written as the JSON Slack expects.
type Block = map[string]any

// Text is mrkdwn text.
func Text(s string) Block { return Block{"type": "mrkdwn", "text": clip(s, 3000)} }

// Plain is plain_text (for buttons, headers, options).
func Plain(s string) Block { return Block{"type": "plain_text", "text": clip(s, 150), "emoji": true} }

// clip keeps text within a Block Kit limit.
func clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

func Header(s string) Block { return Block{"type": "header", "text": Plain(s)} }

func Section(s string) Block { return Block{"type": "section", "text": Text(s)} }

// SectionWith is a section with an accessory (a button, a select, an image).
func SectionWith(s string, accessory Block) Block {
	return Block{"type": "section", "text": Text(s), "accessory": accessory}
}

// Fields is a section of up to 10 short mrkdwn fields, shown in two columns.
func Fields(fields ...string) Block {
	var fs []Block
	for i, f := range fields {
		if i == 10 {
			break
		}
		fs = append(fs, Block{"type": "mrkdwn", "text": clip(f, 2000)})
	}
	return Block{"type": "section", "fields": fs}
}

func Context(items ...string) Block {
	var els []Block
	for _, it := range items {
		els = append(els, Text(it))
	}
	return Block{"type": "context", "elements": els}
}

// ContextImage is a context line with a small image first.
func ContextImage(img, alt string, items ...string) Block {
	els := []Block{{"type": "image", "image_url": img, "alt_text": alt}}
	for _, it := range items {
		els = append(els, Text(it))
	}
	return Block{"type": "context", "elements": els}
}

func Divider() Block { return Block{"type": "divider"} }

func Image(url, alt string) Block { return Block{"type": "image", "image_url": url, "alt_text": alt} }

// Actions is a row of interactive elements; blockID names it in block_actions payloads.
func Actions(blockID string, els ...Block) Block {
	b := Block{"type": "actions", "elements": els}
	if blockID != "" {
		b["block_id"] = blockID
	}
	return b
}

// Button is an interactive button; style is "", "primary" or "danger".
func Button(actionID, label, value, style string) Block {
	b := Block{"type": "button", "action_id": actionID, "text": Plain(label)}
	if value != "" {
		b["value"] = value
	}
	if style != "" {
		b["style"] = style
	}
	return b
}

// LinkButton opens a URL (Slack still sends a block_actions payload, which the app acknowledges).
func LinkButton(actionID, label, url string) Block {
	return Block{"type": "button", "action_id": actionID, "text": Plain(label), "url": url}
}

// Option is one choice in a select or checkbox group.
func Option(label, value string) Block {
	return Block{"text": Plain(clip(label, 75)), "value": value}
}

// MrkdwnOption is a checkbox option with mrkdwn text and a description.
func MrkdwnOption(label, value, desc string) Block {
	o := Block{"text": Text(label), "value": value}
	if desc != "" {
		o["description"] = Text(desc)
	}
	return o
}

// Select is a static_select; initial may be nil.
func Select(actionID, placeholder string, options []Block, initial Block) Block {
	b := Block{"type": "static_select", "action_id": actionID, "placeholder": Plain(placeholder), "options": options}
	if initial != nil {
		b["initial_option"] = initial
	}
	return b
}

// Checkboxes is a checkbox group; initial lists the ticked options (Slack wants them identical to the options).
func Checkboxes(actionID string, options, initial []Block) Block {
	b := Block{"type": "checkboxes", "action_id": actionID, "options": options}
	if len(initial) > 0 {
		b["initial_options"] = initial
	}
	return b
}

// Input is an input block in a modal.
func Input(blockID, label string, element Block, optional bool, hint string) Block {
	b := Block{"type": "input", "block_id": blockID, "label": Plain(label), "element": element, "optional": optional}
	if hint != "" {
		b["hint"] = Plain(hint)
	}
	return b
}

// TextInput is a plain_text_input element.
func TextInput(actionID, initial, placeholder string) Block {
	b := Block{"type": "plain_text_input", "action_id": actionID, "max_length": 100}
	if initial != "" {
		b["initial_value"] = initial
	}
	if placeholder != "" {
		b["placeholder"] = Plain(placeholder)
	}
	return b
}

// Modal is a modal view; callbackID names it in view_submission payloads, meta is private_metadata.
func Modal(callbackID, title, submit, meta string, blocks []Block) map[string]any {
	v := map[string]any{"type": "modal", "callback_id": callbackID, "title": Plain(clip(title, 24)),
		"close": Plain("Cancel"), "blocks": blocks, "private_metadata": meta}
	if submit != "" {
		v["submit"] = Plain(clip(submit, 24))
	}
	return v
}

// Escape makes user text safe inside mrkdwn (Slack's three control characters).
func Escape(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '&':
			out = append(out, []rune("&amp;")...)
		case '<':
			out = append(out, []rune("&lt;")...)
		case '>':
			out = append(out, []rune("&gt;")...)
		default:
			out = append(out, r)
		}
	}
	return string(out)
}

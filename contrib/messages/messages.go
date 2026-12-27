// Package messages shows one-time notifications on the next page a visitor
// sees. It needs sessions.App.
package messages

import (
	"sync"

	"djinn"
	"djinn/contrib/sessions"
)

// App adds messages to a project. Templates get a "messages" variable; looping
// over it marks them as shown.
var App = djinn.App{
	Label: "messages",
	Processors: []func(*djinn.Request) djinn.Vars{func(r *djinn.Request) djinn.Vars {
		// Once, as templates often test for messages before looping over them.
		return djinn.Vars{"messages": sync.OnceValue(func() []Message { return Take(r) })}
	}},
}

const sessionKey = "_messages"

// Message is a notification. Level is "success", "info", "warning" or "error".
type Message struct {
	Level string `json:"level"`
	Text  string `json:"text"`
}

func (m Message) String() string { return m.Text }

// Add queues a message.
func Add(r *djinn.Request, level, text string) {
	s := sessions.Get(r)
	var list []Message
	s.Get(sessionKey, &list)
	_ = s.Set(sessionKey, append(list, Message{level, text})) // always encodable
}

func Success(r *djinn.Request, text string) { Add(r, "success", text) }
func Error(r *djinn.Request, text string)   { Add(r, "error", text) }

// Take returns the queued messages and removes them.
func Take(r *djinn.Request) []Message {
	var list []Message
	s := sessions.Get(r)
	if s.Get(sessionKey, &list) {
		s.Delete(sessionKey)
	}
	return list
}

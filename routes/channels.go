package routes

import "go.laravel.com/routing"

// Channels is empty: realtime delivery uses the chat gateway (/ws), not
// Laravel broadcasting. See docs/adr/0000-laravel-go-modular-monolith.md.
func Channels(channel *routing.Channels) {}

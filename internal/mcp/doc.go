package mcp

// Package mcp serves the portato tools over the Model Context Protocol on
// stdio, one JSON-RPC 2.0 object per line. The protocol layer is written by
// hand, so no MCP SDK reaches the binary; conformance is checked by the
// tests, one of which drives the server through the official client.
//
// The server is one more client of the daemon: every tunnel tool goes
// through the dialer the command passes in. The read-only half never
// changes anything; the mutating half mirrors what the CLI commands
// enable/disable/restart and add/set do, minus every secret (no tool takes
// or returns one) and minus deletion (that stays with `portato rm`). The
// doctor tool runs the local diagnostics corpus instead of dialing the
// daemon - a broken daemon is one of its findings.

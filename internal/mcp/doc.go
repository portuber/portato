package mcp

// Package mcp serves the portato tools over the Model Context Protocol on
// stdio, one JSON-RPC 2.0 object per line. The protocol layer is written by
// hand, so no MCP SDK reaches the binary; conformance is checked by the
// tests, one of which drives the server through the official client.
//
// The server is one more client of the daemon: every tool reads the daemon
// through the dialer the command passes in, and none of them changes a tunnel.

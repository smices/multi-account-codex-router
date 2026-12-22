package main

import "strconv"

// Provide this server to one Codex invocation only. Do not modify shared or
// per-account config, and keep the tool approval prompt explicit.
func geminiSessionArgs(binary string) []string {
	return []string{"-c", "mcp_servers.router_gemini={command=" + strconv.Quote(binary) + `,args=["gemini-stdio"],default_tools_approval_mode="prompt",tool_timeout_sec=110}`}
}

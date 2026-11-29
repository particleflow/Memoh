package computertarget

// PiJSONResult describes the official Pi invocation, not independently verified
// completion of the user's real-world objective. Process exit is separate.
type PiJSONResult struct {
	Outcome    string `json:"outcome"`
	StopReason string `json:"stop_reason,omitempty"`
	Output     string `json:"output,omitempty"`
	Truncated  bool   `json:"truncated"`
	Records    int    `json:"records"`
	// Preflight mirrors the receipt's never-started reason code for the
	// outcome "not_started" (empty before this field existed).
	Preflight string `json:"preflight,omitempty"`
}

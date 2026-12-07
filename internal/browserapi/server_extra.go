package browserapi

// Optional interfaces the panel server (internal/server) uses. Additive only.

// LiveVNC is the part of display_pool.VirtualDisplay the noVNC WebSocket bridge needs in
// per-session display mode: the x11vnc/Xvnc unix socket and the operator-input hook.
type LiveVNC struct {
	// Socket is the unix socket path of the session's VNC server (VirtualDisplay.vnc_socket).
	Socket string
	// NoteInput is VirtualDisplay.note_input: called for every RFB key/pointer event the
	// viewer sends. May be nil.
	NoteInput func()
}

// VNCSocketProvider is BrowserManager.vnc_display(task_id) for per-session displays: the live
// display of task_id's browser (restarting a dead x11vnc), or nil when there is none.
// A Manager whose HasDisplayPool() is true should implement it.
type VNCSocketProvider interface {
	VNCSocket(taskID string) (*LiveVNC, error)
}

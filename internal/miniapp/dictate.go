package miniapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// Dictation turns a recording from a page into text. The text goes back to the
// page only; the user reads it, and sends it like typed text.
type Dictation interface {
	DictationReady(ctx context.Context) bool
	Dictate(ctx context.Context, audio []byte, ext string) (string, error)
}

// ErrDictationBusy is another recording that is not done yet.
var ErrDictationBusy = errors.New("miniapp: another recording is in work")

// maxRecording is two minutes at more than ten times the bit rate that the
// page asks for.
const maxRecording = 10 << 20

// WithDictation turns on the microphone of the note fields.
func (s *Server) WithDictation(d Dictation) *Server {
	s.dictation = d
	return s
}

// recordingExt names the format of a recording by its first bytes. A page
// records WebM, MP4, or Ogg. FFmpeg gets nothing else: it also reads formats
// that name other files.
func recordingExt(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}):
		return ".webm"
	case len(b) > 12 && string(b[4:8]) == "ftyp":
		return ".mp4"
	case bytes.HasPrefix(b, []byte("OggS")):
		return ".ogg"
	}
	return ""
}

// dictate answers a recording with its text. It needs what sending notes needs.
func (s *Server) dictate(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	p, ok := s.loadKind(w, r, "")
	if !ok {
		return
	}
	fail := func(code int, text string) {
		b, _ := json.Marshal(map[string]string{"error": text})
		http.Error(w, string(b), code)
	}
	if conv, _ := s.notesTo(p); conv <= 0 || s.dictation == nil {
		fail(http.StatusNotFound, "This page takes no recordings.")
		return
	}
	if !s.canSendBoundMessage(r) {
		fail(http.StatusForbidden, "This page cannot record now. Close it and open it again.")
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "audio/") { // no form of another site can send this
		fail(http.StatusUnsupportedMediaType, "Send audio.")
		return
	}
	audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecording))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			fail(http.StatusRequestEntityTooLarge, "The recording is too long.")
			return
		}
		fail(http.StatusBadRequest, "The recording did not arrive whole. Try again.")
		return
	}
	ext := recordingExt(audio)
	if ext == "" {
		fail(http.StatusUnsupportedMediaType, "This recording has a format that rex-tg does not know.")
		return
	}
	text, err := s.dictation.Dictate(r.Context(), audio, ext)
	switch {
	case errors.Is(err, ErrDictationBusy):
		fail(http.StatusConflict, "Another recording is still in work. Try again in a moment.")
	case err != nil:
		fail(http.StatusBadGateway, "The Mac could not turn the recording into text. Check Hex on the Mac.")
	default:
		_ = json.NewEncoder(w).Encode(map[string]string{"text": text})
	}
}

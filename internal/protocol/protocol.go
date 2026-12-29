// Package protocol defines the compact binary wire protocol spoken over
// multiplexed AltDrive streams (both QUIC and AltEngine ChannelStream relays).
package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Op identifies a VFS RPC operation on a stream.
type Op uint8

const (
	OpHandshake       Op = 1
	OpStat            Op = 2
	OpListDir         Op = 3
	OpReadRange       Op = 4
	OpWriteRange      Op = 5
	OpMkdir           Op = 6
	OpRemove          Op = 7
	OpRename          Op = 8
	OpTruncate        Op = 9
	OpSubscribeEvents Op = 10
)

// Status represents a wire-level RPC status code.
type Status uint8

const (
	StatusOK         Status = 0
	StatusNotFound   Status = 1
	StatusPermDenied Status = 2
	StatusExists     Status = 3
	StatusInvalid    Status = 4
	StatusConflict   Status = 5
	StatusInternal   Status = 6
)

const (
	// MaxMetaBytes bounds JSON control headers per frame.
	MaxMetaBytes = 1 << 20 // 1 MiB (generous for large directory listings)
	// MaxPayloadBytes bounds binary chunk payloads per single RPC frame.
	MaxPayloadBytes = 4 << 20 // 4 MiB
)

// WireError wraps a protocol status and diagnostic message.
type WireError struct {
	Status  Status
	Message string
}

func (e *WireError) Error() string {
	return fmt.Sprintf("protocol status %d: %s", e.Status, e.Message)
}

// Entry describes a file or directory inside a shared folder.
type Entry struct {
	Name    string `json:"name"`
	Path    string `json:"path"` // Clean slash-separated relative path ("" for root)
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mode    uint32 `json:"mode"`
	ModTime int64  `json:"mtime_ns"`
	ETag    string `json:"etag,omitempty"`
}

type HandshakeReq struct {
	ShareID string `json:"share_id"`
	Version string `json:"version"`
}

type HandshakeResp struct {
	ShareID   string `json:"share_id"`
	ShareName string `json:"share_name"`
	ReadOnly  bool   `json:"read_only"`
	Root      Entry  `json:"root"`
}

type PathReq struct {
	Path string `json:"path"`
}

type StatResp struct {
	Entry Entry `json:"entry"`
}

type ListDirResp struct {
	Entries []Entry `json:"entries"`
}

type ReadRangeReq struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
	Length int    `json:"length"`
}

type ReadRangeResp struct {
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime_ns"`
	EOF     bool   `json:"eof"`
	ETag    string `json:"etag,omitempty"`
}

type WriteRangeReq struct {
	Path     string `json:"path"`
	Offset   int64  `json:"offset"`
	Create   bool   `json:"create,omitempty"`
	Truncate bool   `json:"truncate,omitempty"`
	Mode     uint32 `json:"mode,omitempty"`
}

type WriteRangeResp struct {
	Written int   `json:"written"`
	Entry   Entry `json:"entry"`
}

type MkdirReq struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode,omitempty"`
}

type RemoveReq struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

type RenameReq struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

type TruncateReq struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// ChangeEvent is pushed over an OpSubscribeEvents stream when the host folder changes.
type ChangeEvent struct {
	Op      string `json:"op"` // "write", "create", "remove", "rename", "chmod"
	Path    string `json:"path"`
	NewPath string `json:"new_path,omitempty"`
	Entry   *Entry `json:"entry,omitempty"`
}

type errorBody struct {
	Error string `json:"error"`
}

// Frame layout on the wire:
//   u8      code (Op for request, Status for response)
//   u32 BE  metaLen
//   u32 BE  payloadLen
//   bytes   meta (JSON)
//   bytes   payload (raw binary)

// WriteRequest writes an RPC request frame to w.
func WriteRequest(w io.Writer, op Op, meta any, payload []byte) error {
	return writeFrame(w, uint8(op), meta, payload)
}

// ReadRequest reads an RPC request frame from r.
func ReadRequest(r io.Reader) (Op, []byte, []byte, error) {
	code, meta, payload, err := readFrame(r)
	return Op(code), meta, payload, err
}

// WriteResponse writes an RPC response frame to w.
func WriteResponse(w io.Writer, status Status, meta any, payload []byte) error {
	return writeFrame(w, uint8(status), meta, payload)
}

// WriteError writes an error response frame with the given status and message.
func WriteError(w io.Writer, status Status, msg string) error {
	return writeFrame(w, uint8(status), errorBody{Error: msg}, nil)
}

// ReadResponse reads an RPC response frame and returns *WireError if status != StatusOK.
func ReadResponse(r io.Reader, outMeta any) ([]byte, error) {
	code, meta, payload, err := readFrame(r)
	if err != nil {
		return nil, err
	}
	st := Status(code)
	if st != StatusOK {
		var eb errorBody
		_ = json.Unmarshal(meta, &eb)
		if eb.Error == "" {
			eb.Error = "remote error"
		}
		return nil, &WireError{Status: st, Message: eb.Error}
	}
	if outMeta != nil && len(meta) > 0 {
		if err := json.Unmarshal(meta, outMeta); err != nil {
			return nil, fmt.Errorf("protocol: decode response meta: %w", err)
		}
	}
	return payload, nil
}

func writeFrame(w io.Writer, code uint8, meta any, payload []byte) error {
	var metaBytes []byte
	if meta != nil {
		var err error
		metaBytes, err = json.Marshal(meta)
		if err != nil {
			return fmt.Errorf("protocol: marshal meta: %w", err)
		}
	}
	if len(metaBytes) > MaxMetaBytes {
		return fmt.Errorf("protocol: meta %d exceeds %d bytes", len(metaBytes), MaxMetaBytes)
	}
	if len(payload) > MaxPayloadBytes {
		return fmt.Errorf("protocol: payload %d exceeds %d bytes", len(payload), MaxPayloadBytes)
	}
	var hdr [9]byte
	hdr[0] = code
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(metaBytes)))
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(metaBytes) > 0 {
		if _, err := w.Write(metaBytes); err != nil {
			return err
		}
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func readFrame(r io.Reader) (uint8, []byte, []byte, error) {
	var hdr [9]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, nil, err
	}
	code := hdr[0]
	metaLen := binary.BigEndian.Uint32(hdr[1:5])
	payloadLen := binary.BigEndian.Uint32(hdr[5:9])
	if metaLen > MaxMetaBytes {
		return 0, nil, nil, fmt.Errorf("protocol: meta length %d exceeds limit", metaLen)
	}
	if payloadLen > MaxPayloadBytes {
		return 0, nil, nil, fmt.Errorf("protocol: payload length %d exceeds limit", payloadLen)
	}
	var meta []byte
	if metaLen > 0 {
		meta = make([]byte, metaLen)
		if _, err := io.ReadFull(r, meta); err != nil {
			return 0, nil, nil, err
		}
	}
	var payload []byte
	if payloadLen > 0 {
		payload = make([]byte, payloadLen)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, nil, err
		}
	}
	return code, meta, payload, nil
}

// IsNotFound reports whether err is a WireError with StatusNotFound.
func IsNotFound(err error) bool {
	var we *WireError
	return errors.As(err, &we) && we.Status == StatusNotFound
}

// IsPermDenied reports whether err is a WireError with StatusPermDenied.
func IsPermDenied(err error) bool {
	var we *WireError
	return errors.As(err, &we) && we.Status == StatusPermDenied
}

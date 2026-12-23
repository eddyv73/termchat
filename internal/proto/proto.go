// Package proto is the contract between termchat-server and the termchat
// client. Both sides import it; neither side may change it unilaterally.
//
// # Transport
//
// Everything runs over TLS on one port.
//
// HTTP (JSON unless noted). Errors: non-2xx with body ErrorData.
//
//	POST /api/register   RegisterReq -> AuthResp
//	POST /api/login      LoginReq    -> AuthResp
//	POST /api/files?conv=<id>&name=<filename>
//	     Authorization: Bearer <token>; body = raw file bytes.
//	     Stores the file and posts a Message carrying it into the
//	     conversation (members get an EvMessage). Response: Message.
//	     413 if larger than the server limit.
//	GET  /api/files/<fileID>
//	     Authorization: Bearer <token>; only members of the file's
//	     conversation. Response: raw bytes, Content-Disposition set.
//	GET  /ws
//	     Authorization: Bearer <token>; upgrades to WebSocket.
//
// WebSocket: each text frame is one Envelope. The server sends EvReady
// first. A client request may carry Ref; the server's direct reply
// (the matching event, EvOK, or EvError) echoes that Ref. Broadcasts
// caused by other users carry no Ref.
package proto

import "encoding/json"

// Envelope is one WebSocket frame.
type Envelope struct {
	Type string          `json:"type"`
	Ref  string          `json:"ref,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// Pack builds an Envelope from a typed payload (nil for no payload).
func Pack(typ, ref string, data any) (Envelope, error) {
	e := Envelope{Type: typ, Ref: ref}
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return e, err
		}
		e.Data = b
	}
	return e, nil
}

// Unpack decodes an Envelope payload into v.
func (e Envelope) Unpack(v any) error { return json.Unmarshal(e.Data, v) }

// Conversation kinds.
const (
	KindChannel = "channel" // public on the server: anyone can list and join
	KindGroup   = "group"   // private: join only when a member invites you
	KindDM      = "dm"      // exactly two users
)

// GeneralChannel always exists; every user is joined at registration and
// nobody can leave it.
const GeneralChannel = "general"

// ---- Shared objects ----

type User struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Admin  bool   `json:"admin,omitempty"`
	Online bool   `json:"online,omitempty"`
}

type Conversation struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`   // channels and groups; empty for DMs
	Peer    int64  `json:"peer,omitempty"`   // DMs: the other user's ID
	Members int    `json:"members"`          // member count
	Joined  bool   `json:"joined"`           // whether the receiving user is a member
	Unread  int    `json:"unread,omitempty"` // messages after the user's read mark
	// Last is the newest message, for chat-list previews and ordering. Set
	// only for members (never in EvChannels for unjoined channels); nil when
	// the conversation is empty. Clients keep it current from EvMessage; the
	// server re-sends EvConv when the newest message is deleted.
	Last *Message `json:"last,omitempty"`
}

type File struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type Message struct {
	ID       int64  `json:"id"` // increasing within the server
	Conv     int64  `json:"conv"`
	From     int64  `json:"from"`
	FromName string `json:"from_name"`
	Text     string `json:"text,omitempty"`
	File     *File  `json:"file,omitempty"`
	At       int64  `json:"at"` // unix milliseconds
}

// ---- HTTP payloads ----

type RegisterReq struct {
	Username string `json:"username"` // 2-24 chars: a-z 0-9 _ - (lowercased by server)
	Password string `json:"password"` // min 8 chars
	Invite   string `json:"invite,omitempty"`
	PubKey   string `json:"pubkey,omitempty"` // base64 X25519 public key; stored, unused for now
}

type LoginReq struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type AuthResp struct {
	Token string `json:"token"`
	User  User   `json:"user"`
}

// ---- Client -> server ----

const (
	CmdSend     = "send"     // SendData      -> EvMessage (to all members, Ref to sender)
	CmdHistory  = "history"  // HistoryReq    -> EvHistory
	CmdChannels = "channels" // (no payload)  -> EvChannels: every channel, Joined set
	CmdCreate   = "create"   // CreateData    -> EvConv
	CmdJoin     = "join"     // ConvRef       -> EvConv (channels only)
	CmdLeave    = "leave"    // ConvRef       -> EvConvGone (channels and groups)
	CmdDM       = "dm"       // UserRef       -> EvConv (existing or new DM)
	CmdInvite   = "invite"   // InviteData    -> EvOK; the invitee gets EvConv
	CmdMembers  = "members"  // ConvRef       -> EvMembers
	CmdTyping   = "typing"   // ConvRef       -> (no reply) EvTyping to other members
	CmdRead     = "read"     // ReadData      -> (no reply) sets the read mark
	CmdDelete   = "delete"   // MsgRef        -> EvDeleted to all members (author or admin)
	CmdMkInvite = "mkinvite" // (no payload)  -> EvInviteCode (admin only)
)

type SendData struct {
	Conv int64  `json:"conv"`
	Text string `json:"text"` // 1-4000 chars after trimming
}

type HistoryReq struct {
	Conv   int64 `json:"conv"`
	Before int64 `json:"before,omitempty"` // message ID; 0 = newest
	Limit  int   `json:"limit,omitempty"`  // default 50, max 200
}

type CreateData struct {
	Kind    string  `json:"kind"`              // KindChannel or KindGroup
	Name    string  `json:"name"`              // 2-32 chars: a-z 0-9 _ -
	Members []int64 `json:"members,omitempty"` // groups: users to add at creation
}

type ConvRef struct {
	Conv int64 `json:"conv"`
}

type UserRef struct {
	User int64 `json:"user"`
}

type MsgRef struct {
	Msg int64 `json:"msg"`
}

type InviteData struct {
	Conv int64 `json:"conv"` // a group the sender belongs to
	User int64 `json:"user"`
}

type ReadData struct {
	Conv int64 `json:"conv"`
	Msg  int64 `json:"msg"` // everything up to and including this ID is read
}

// ---- Server -> client ----

const (
	EvReady      = "ready"       // ReadyData; first frame after connecting
	EvOK         = "ok"          // (no payload) success with nothing else to say
	EvError      = "error"       // ErrorData
	EvMessage    = "message"     // Message
	EvHistory    = "history"     // HistoryData
	EvChannels   = "channels"    // ChannelsData
	EvConv       = "conv"        // Conversation: added or updated for this user
	EvConvGone   = "conv_gone"   // ConvRef: user is no longer a member
	EvMembers    = "members"     // MembersData
	EvPresence   = "presence"    // PresenceData
	EvUser       = "user"        // User: someone new registered
	EvTyping     = "typing"      // TypingData
	EvDeleted    = "deleted"     // DeletedData
	EvInviteCode = "invite_code" // InviteCodeData
)

type ReadyData struct {
	Me    User           `json:"me"`
	Convs []Conversation `json:"convs"` // conversations the user is a member of
	Users []User         `json:"users"` // every user on the server, with presence
	// MaxFileBytes is the upload limit the server enforces.
	MaxFileBytes int64 `json:"max_file_bytes"`
}

// Error codes.
const (
	ErrBadRequest = "bad_request"
	ErrAuth       = "auth"      // bad credentials or token
	ErrForbidden  = "forbidden" // not a member / not allowed
	ErrNotFound   = "not_found"
	ErrConflict   = "conflict" // name taken
	ErrInvite     = "invite"   // registration needs a valid invite code
	ErrTooLarge   = "too_large"
	ErrInternal   = "internal"
)

type ErrorData struct {
	Code    string `json:"code"`
	Message string `json:"message"` // human-readable, Spanish
}

type HistoryData struct {
	Conv     int64     `json:"conv"`
	Messages []Message `json:"messages"` // oldest first
	More     bool      `json:"more"`     // older messages exist
}

type ChannelsData struct {
	Channels []Conversation `json:"channels"`
}

type MembersData struct {
	Conv  int64  `json:"conv"`
	Users []User `json:"users"`
}

type PresenceData struct {
	User   int64 `json:"user"`
	Online bool  `json:"online"`
}

type TypingData struct {
	Conv int64 `json:"conv"`
	User int64 `json:"user"`
}

type DeletedData struct {
	Conv int64 `json:"conv"`
	Msg  int64 `json:"msg"`
}

type InviteCodeData struct {
	Code string `json:"code"` // single use
}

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
//	POST /api/files?conv=<id>&name=<filename>[&reply_to=<msgID>]
//	     Authorization: Bearer <token>; body = raw file bytes.
//	     Stores the file and posts a Message carrying it into the
//	     conversation (members get an EvMessage). Response: Message.
//	     413 if larger than the server limit.
//	GET  /api/files/<fileID>
//	     Authorization: Bearer <token>; only members of the file's
//	     conversation. Response: raw bytes, Content-Disposition set.
//	POST /api/password   PasswordReq -> AuthResp
//	     Authorization: Bearer <token>. Changes the password, revokes every
//	     other session of the user and returns a fresh token for this one.
//	POST /api/logout
//	     Authorization: Bearer <token>. Revokes that token. 204.
//	GET  /ws
//	     Authorization: Bearer <token>; upgrades to WebSocket.
//
// WebSocket: each text frame is one Envelope. The server sends EvReady
// first. A client request may carry Ref; the server's direct reply
// (the matching event, EvOK, or EvError) echoes that Ref. Broadcasts
// caused by other users carry no Ref.
//
// # Sessions
//
// A session is one token. It expires after SessionIdleDays without use and
// can be revoked (logout, password change, CmdRevoke, disabling the user). A
// revoked or expired token gets 401 ErrAuth on HTTP and its WebSocket is
// closed by the server.
//
// # Roles
//
// Server admins (User.Admin) manage accounts: invites, CmdSetAdmin,
// CmdSetDisabled, CmdResetPassword. The server always keeps at least one
// enabled admin.
//
// Group admins manage one group: CmdRename, CmdKick, CmdSetGroupAdmin. The
// creator of a group is its first admin; when the last group admin leaves,
// the longest-standing member becomes admin. In channels (KindChannel) the
// server admins act as group admins; GeneralChannel cannot be renamed and
// nobody can be kicked from it. DMs have no admins.
//
// # Messages
//
// Text may span several lines: "\n" is kept, every other control character
// is dropped by the server, and leading/trailing whitespace is trimmed.
//
// A message can answer an earlier one of the same conversation
// (SendData.ReplyTo); the server attaches a Reply snapshot each time it
// delivers the message. Only the author can edit a message, only its text,
// and file messages cannot be edited; every member gets EvEdited.
//
// # Read marks
//
// Each member has a read mark per conversation: the newest message ID they
// have read. CmdRead moves it forward (never back) and the other members
// get EvRead. Conversation.Reads carries the marks of the other members, so
// a client can show a message of its own as read once every other member's
// mark has reached it.
package proto

import "encoding/json"

// SessionIdleDays is how long an unused session stays valid.
const SessionIdleDays = 30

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
	// Disabled accounts cannot log in and have no sessions.
	Disabled bool `json:"disabled,omitempty"`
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
	// Admin says whether the receiving user may manage this conversation
	// (see Roles in the package comment).
	Admin bool `json:"admin,omitempty"`
	// Muted is the receiving user's own setting (CmdMute): a muted
	// conversation still counts unread messages but must not ring or notify.
	Muted bool `json:"muted,omitempty"`
	// Reads holds the read mark of every other member (never the receiving
	// user's own). Set only for members. Kept current from EvRead.
	Reads []ReadMark `json:"reads,omitempty"`
}

// ReadMark says that User has read everything up to and including Msg.
type ReadMark struct {
	User int64 `json:"user"`
	Msg  int64 `json:"msg"` // 0 = nothing read yet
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
	// Edited is when the text was last changed (unix milliseconds); 0 if
	// never.
	Edited int64 `json:"edited,omitempty"`
	// Reply is set when the message answers another one.
	Reply *Reply `json:"reply,omitempty"`
}

// Reply is a snapshot of the message being answered, taken when the answer
// is delivered (so it reflects later edits of the original).
type Reply struct {
	ID       int64  `json:"id"`
	From     int64  `json:"from,omitempty"`
	FromName string `json:"from_name,omitempty"`
	// Text is the original text cut to ReplySnippetLen runes, or the file
	// name for a file message.
	Text string `json:"text,omitempty"`
	File bool   `json:"file,omitempty"` // the original is a file message
	// Gone is set when the original was deleted; only ID is set then.
	Gone bool `json:"gone,omitempty"`
}

// ReplySnippetLen is the longest Reply.Text, in runes.
const ReplySnippetLen = 140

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
	// MustChangePassword is set after an admin reset: the client must send
	// the user to the change-password dialog before anything else.
	MustChangePassword bool `json:"must_change_password,omitempty"`
}

type PasswordReq struct {
	Old string `json:"old"`
	New string `json:"new"` // min 8 chars, different from Old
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
	CmdEdit     = "edit"     // EditData      -> EvEdited to all members (author only, text messages)
	CmdSearch   = "search"   // SearchReq     -> EvSearch
	CmdMute     = "mute"     // MuteData      -> EvConv to every session of the sender

	// Sessions (any user, own sessions only).
	CmdSessions = "sessions" // (no payload)  -> EvSessions
	CmdRevoke   = "revoke"   // RevokeData    -> EvSessions (the updated list)

	// Server administration (server admins only).
	CmdSetAdmin      = "set_admin"      // SetFlagData -> EvOK; EvUser to everyone
	CmdSetDisabled   = "set_disabled"   // SetFlagData -> EvOK; EvUser to everyone; revokes the user's sessions
	CmdResetPassword = "reset_password" // UserRef     -> EvTempPassword; revokes the user's sessions

	// Group administration (group admins, see Roles).
	CmdRename        = "rename"          // RenameData       -> EvConv to every member
	CmdKick          = "kick"            // InviteData       -> EvOK; EvConvGone to the removed user, EvConv to the rest
	CmdSetGroupAdmin = "set_group_admin" // GroupAdminData   -> EvMembers to the sender; EvConv to the affected user
)

type SendData struct {
	Conv int64  `json:"conv"`
	Text string `json:"text"` // 1-4000 chars after trimming; may contain "\n"
	// ReplyTo is the ID of a message of the same conversation being
	// answered; 0 for none. ErrNotFound if it does not exist there.
	ReplyTo int64 `json:"reply_to,omitempty"`
}

type EditData struct {
	Msg  int64  `json:"msg"`
	Text string `json:"text"` // same rules as SendData.Text
}

// SearchReq looks for messages whose text or file name contains Query,
// ignoring case and accents, in conversations the sender belongs to.
type SearchReq struct {
	Query  string `json:"query"`            // 2-100 chars after trimming
	Conv   int64  `json:"conv,omitempty"`   // 0 = every conversation of the sender
	Before int64  `json:"before,omitempty"` // message ID; 0 = start from the newest
	Limit  int    `json:"limit,omitempty"`  // default 30, max 100
}

type MuteData struct {
	Conv int64 `json:"conv"`
	On   bool  `json:"on"`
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

type RevokeData struct {
	Session int64 `json:"session"` // a Session.ID of the sender; 0 = every session except the current one
}

// SetFlagData turns a per-user flag on or off (CmdSetAdmin, CmdSetDisabled).
// Admins cannot change their own flags.
type SetFlagData struct {
	User int64 `json:"user"`
	On   bool  `json:"on"`
}

type RenameData struct {
	Conv int64  `json:"conv"`
	Name string `json:"name"` // same rules as CreateData.Name
}

type GroupAdminData struct {
	Conv int64 `json:"conv"`
	User int64 `json:"user"` // a member of the group
	On   bool  `json:"on"`   // a group always keeps at least one admin
}

type ReadData struct {
	Conv int64 `json:"conv"`
	Msg  int64 `json:"msg"` // everything up to and including this ID is read
}

// ---- Server -> client ----

const (
	EvReady        = "ready"         // ReadyData; first frame after connecting
	EvOK           = "ok"            // (no payload) success with nothing else to say
	EvError        = "error"         // ErrorData
	EvMessage      = "message"       // Message
	EvHistory      = "history"       // HistoryData
	EvChannels     = "channels"      // ChannelsData
	EvConv         = "conv"          // Conversation: added or updated for this user
	EvConvGone     = "conv_gone"     // ConvRef: user is no longer a member
	EvMembers      = "members"       // MembersData
	EvPresence     = "presence"      // PresenceData
	EvUser         = "user"          // User: someone registered or their flags changed
	EvTyping       = "typing"        // TypingData
	EvDeleted      = "deleted"       // DeletedData
	EvInviteCode   = "invite_code"   // InviteCodeData
	EvSessions     = "sessions"      // SessionsData
	EvTempPassword = "temp_password" // TempPasswordData
	EvEdited       = "edited"        // Message: the full message after an edit
	EvRead         = "read"          // ReadEvent: another member moved their read mark
	EvSearch       = "search"        // SearchData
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
	ErrRateLimit  = "rate_limit" // too many attempts; HTTP 429
	ErrDisabled   = "disabled"   // the account is disabled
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
	// Admins lists the user IDs that may manage the conversation.
	Admins []int64 `json:"admins,omitempty"`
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

// ReadEvent is sent to the other members of Conv, and to the reader's other
// sessions, when a read mark moves forward.
type ReadEvent struct {
	Conv int64 `json:"conv"`
	User int64 `json:"user"`
	Msg  int64 `json:"msg"`
}

type SearchData struct {
	Query    string    `json:"query"`
	Conv     int64     `json:"conv,omitempty"`
	Messages []Message `json:"messages"` // newest first
	// More says older matches may exist: ask again with Before set to
	// Next. Next can be lower than the last match's ID, because the server
	// scans a bounded number of messages per request.
	More bool  `json:"more"`
	Next int64 `json:"next,omitempty"`
}

type InviteCodeData struct {
	Code string `json:"code"` // single use
}

// Session describes one open session of the user.
type Session struct {
	ID       int64  `json:"id"`
	Created  int64  `json:"created"`        // unix milliseconds
	LastSeen int64  `json:"last_seen"`      // unix milliseconds
	Addr     string `json:"addr,omitempty"` // IP it was last used from
	Current  bool   `json:"current,omitempty"`
}

type SessionsData struct {
	Sessions []Session `json:"sessions"` // newest first
}

// TempPasswordData carries a one-time password generated by CmdResetPassword.
// The admin hands it to the user out of band; logging in with it sets
// AuthResp.MustChangePassword.
type TempPasswordData struct {
	User     int64  `json:"user"`
	Password string `json:"password"`
}

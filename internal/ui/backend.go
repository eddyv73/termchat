// Package ui is the termchat terminal interface (Bubble Tea v2).
package ui

import (
	"context"
	"time"

	"github.com/eddyv73/termchat/internal/client"
	"github.com/eddyv73/termchat/internal/proto"
)

// Backend is what the interface needs from the connection layer. The real
// implementation wraps *client.Client; tests use a fake.
type Backend interface {
	Server() string
	// Login reports AuthResp.MustChangePassword after an admin reset.
	Login(username, password string) (proto.AuthResp, error)
	Register(username, password, invite string) (proto.AuthResp, error)
	Trust(fingerprint string) error
	Start(handler func(client.Event))
	Close()
	// Logout forgets the session locally and revokes it on the server. It
	// may block on the network: call it from a command.
	Logout() error
	// ChangePassword blocks; on success the backend already uses the fresh
	// token the server returned.
	ChangePassword(old, new string) (proto.AuthResp, error)

	// Send posts a message; replyTo is the message being answered, or 0.
	Send(conv int64, text string, replyTo int64) (string, error)
	Edit(msg int64, text string) (string, error)
	// Search: conv 0 is every chat; before continues from SearchData.Next.
	Search(query string, conv, before int64, limit int) (string, error)
	Mute(conv int64, on bool) (string, error)
	History(conv, before int64, limit int) (string, error)
	Create(kind, name string, members []int64) (string, error)
	Leave(conv int64) (string, error)
	DM(user int64) (string, error)
	Invite(conv, user int64) (string, error)
	Members(conv int64) (string, error)
	Typing(conv int64) (string, error)
	Read(conv, msg int64) (string, error)
	Delete(msg int64) (string, error)
	MkInvite() (string, error)

	Sessions() (string, error)
	Revoke(session int64) (string, error)
	SetAdmin(user int64, on bool) (string, error)
	SetDisabled(user int64, on bool) (string, error)
	ResetPassword(user int64) (string, error)
	Rename(conv int64, name string) (string, error)
	Kick(conv, user int64) (string, error)
	SetGroupAdmin(conv, user int64, on bool) (string, error)

	Upload(conv int64, path string, replyTo int64) (proto.Message, error)
	Download(fileID int64) (string, error)
	// Fetch returns a file's bytes in memory (image previews).
	Fetch(fileID int64) ([]byte, error)
}

// clientBackend adapts *client.Client, adding timeouts to blocking calls.
type clientBackend struct {
	*client.Client
}

// NewClientBackend wraps a client for use by the interface.
func NewClientBackend(c *client.Client) Backend { return clientBackend{c} }

const (
	authTimeout     = 20 * time.Second
	logoutTimeout   = 5 * time.Second
	transferTimeout = 15 * time.Minute
)

func (b clientBackend) Login(username, password string) (proto.AuthResp, error) {
	ctx, cancel := context.WithTimeout(context.Background(), authTimeout)
	defer cancel()
	return b.Client.Login(ctx, username, password)
}

func (b clientBackend) Register(username, password, invite string) (proto.AuthResp, error) {
	ctx, cancel := context.WithTimeout(context.Background(), authTimeout)
	defer cancel()
	return b.Client.Register(ctx, username, password, invite)
}

func (b clientBackend) Logout() error {
	ctx, cancel := context.WithTimeout(context.Background(), logoutTimeout)
	defer cancel()
	return b.Client.Logout(ctx)
}

func (b clientBackend) ChangePassword(old, new string) (proto.AuthResp, error) {
	ctx, cancel := context.WithTimeout(context.Background(), authTimeout)
	defer cancel()
	return b.Client.ChangePassword(ctx, old, new)
}

func (b clientBackend) Upload(conv int64, path string, replyTo int64) (proto.Message, error) {
	ctx, cancel := context.WithTimeout(context.Background(), transferTimeout)
	defer cancel()
	return b.Client.UploadFile(ctx, conv, path, replyTo)
}

func (b clientBackend) Download(fileID int64) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), transferTimeout)
	defer cancel()
	return b.Client.DownloadFile(ctx, fileID, "")
}

func (b clientBackend) Fetch(fileID int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), transferTimeout)
	defer cancel()
	return b.Client.FetchFile(ctx, fileID)
}

package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strconv"
	"sync"

	"github.com/gotd/td/telegram"
	qdialogs "github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
)

// TGClientImpl wraps a gotd client with the small surface the relay needs.
type TGClientImpl struct {
	cl  *telegram.Client
	api *tg.Client

	mu      sync.Mutex
	peers   map[int64]tg.InputPeerClass
	dialogs []TGDialog
	rs      *RuleState
}

func newTGClientImpl(cl *telegram.Client) *TGClientImpl {
	return &TGClientImpl{cl: cl, api: cl.API(), peers: map[int64]tg.InputPeerClass{}, rs: newRuleState()}
}

func (c *TGClientImpl) RuleState() *RuleState { return c.rs }

func peerChatID(p tg.PeerClass) int64 {
	switch x := p.(type) {
	case *tg.PeerUser:
		return x.UserID
	case *tg.PeerChat:
		return -x.ChatID
	case *tg.PeerChannel:
		return -1000000000000 - x.ChannelID
	}
	return 0
}

func peerUserID(p tg.PeerClass) int64 {
	if x, ok := p.(*tg.PeerUser); ok {
		return x.UserID
	}
	return 0
}

func dialogLists(res tg.MessagesDialogsClass) ([]tg.DialogClass, []tg.ChatClass, []tg.UserClass) {
	switch r := res.(type) {
	case *tg.MessagesDialogs:
		return r.Dialogs, r.Chats, r.Users
	case *tg.MessagesDialogsSlice:
		return r.Dialogs, r.Chats, r.Users
	}
	return nil, nil, nil
}

// GetDialogs fetches the dialog list (used by login state and rule aliases).
func (c *TGClientImpl) GetDialogs(ctx context.Context) ([]TGDialog, error) {
	ctx, cancel := context.WithTimeout(ctx, dialogRequestTimeout)
	defer cancel()
	return c.collectDialogs(ctx, qdialogs.NewQueryBuilder(c.api).GetDialogs())
}

func (c *TGClientImpl) collectDialogs(ctx context.Context, query qdialogs.Query) ([]TGDialog, error) {
	// Start fetching pages directly; Collect would issue an extra count RPC.
	iter := qdialogs.NewIterator(query, 100)
	out := make([]TGDialog, 0, 100)
	seen := map[int64]struct{}{}
	peers := map[int64]tg.InputPeerClass{}
	for iter.Next(ctx) {
		e := iter.Value()
		d, ok := e.Dialog.(*tg.Dialog)
		if !ok {
			continue
		}
		info := TGDialog{ID: peerChatID(d.Peer), Pts: d.Pts}
		switch p := d.Peer.(type) {
		case *tg.PeerUser:
			if u, ok := e.Entities.User(p.UserID); ok {
				info.Name = displayNameUser(u)
				info.Username = u.Username
				info.Left = u.Deleted
			}
		case *tg.PeerChat:
			if ch, ok := e.Entities.Chat(p.ChatID); ok {
				info.Name = ch.Title
				info.IsGroup = true
				info.Left, info.Deactivated, info.NoForwards = ch.Left, ch.Deactivated, ch.Noforwards
			} else {
				info.Unavailable = true
			}
		case *tg.PeerChannel:
			if ch, ok := e.Entities.Channel(p.ChannelID); ok {
				info.Name = ch.Title
				info.Username = ch.Username
				for _, un := range ch.Usernames {
					if un.Active {
						info.Usernames = append(info.Usernames, un.Username)
					}
				}
				info.IsChannel = true
				info.IsGroup = ch.Megagroup
				info.Left, info.NoForwards = ch.Left, ch.Noforwards
				info.AccessHash = ch.AccessHash
			} else {
				info.Unavailable = true
			}
		}
		if e.Peer != nil {
			peers[info.ID] = e.Peer
		}
		if info.Name == "" {
			info.Name = strconv.FormatInt(info.ID, 10)
		}
		if _, exists := seen[info.ID]; !exists {
			seen[info.ID] = struct{}{}
			out = append(out, info)
		}
	}
	if err := iter.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.peers = peers
	c.dialogs = out
	c.mu.Unlock()
	return out, nil
}

func displayNameUser(u *tg.User) string {
	if u.FirstName != "" {
		s := u.FirstName
		if u.LastName != "" {
			s += " " + u.LastName
		}
		return s
	}
	if u.Username != "" {
		return u.Username
	}
	return strconv.FormatInt(u.ID, 10)
}

func (c *TGClientImpl) ResolveInputUser(ctx context.Context, id int64) (bool, error) {
	c.mu.Lock()
	p, ok := c.peers[id]
	c.mu.Unlock()
	if !ok {
		return false, nil
	}
	switch p.(type) {
	case *tg.InputPeerUser, *tg.InputPeerUserFromMessage, *tg.InputPeerSelf:
		return true, nil
	}
	return false, nil
}

func (c *TGClientImpl) peerFor(id int64) tg.InputPeerClass {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := c.peers[id]; ok {
		return p
	}
	return nil
}

func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]) & 0x7fffffffffffffff)
}

func (c *TGClientImpl) SendText(ctx context.Context, target int64, text string, spoiler bool) error {
	peer := c.peerFor(target)
	if peer == nil {
		return fmt.Errorf("target is not a private chat")
	}
	req := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: randomID(), NoWebpage: true}
	if spoiler && text != "" {
		req.Entities = []tg.MessageEntityClass{&tg.MessageEntitySpoiler{Offset: 0, Length: utf16Len(text)}}
	}
	_, err := c.api.MessagesSendMessage(ctx, req)
	return err
}

func (c *TGClientImpl) SendPhoto(ctx context.Context, target int64, photo *TGPhoto, caption string, spoiler bool) error {
	peer := c.peerFor(target)
	if peer == nil {
		return fmt.Errorf("target is not a private chat")
	}
	media := &tg.InputMediaPhoto{ID: &tg.InputPhoto{ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference}, Spoiler: spoiler}
	req := &tg.MessagesSendMediaRequest{Peer: peer, Media: media, Message: caption, RandomID: randomID()}
	if caption != "" && spoiler {
		req.Entities = []tg.MessageEntityClass{&tg.MessageEntitySpoiler{Offset: 0, Length: utf16Len(caption)}}
	}
	_, err := c.api.MessagesSendMedia(ctx, req)
	return err
}

// tgMessageFromGotd converts a received tg.Message to the transport-neutral model.
func tgMessageFromGotd(m *tg.Message) *TGMessage {
	out := &TGMessage{ID: m.ID, ChatID: peerChatID(m.PeerID), Out: m.Out, Text: m.Message, GroupedID: m.GroupedID, NoForwards: m.Noforwards}
	if m.FromID != nil {
		out.SenderID = peerUserID(m.FromID)
	}
	for _, e := range m.Entities {
		switch x := e.(type) {
		case *tg.MessageEntityTextURL:
			out.Entities = append(out.Entities, TGEntity{Type: "text_url", Offset: x.Offset, Length: x.Length, URL: x.URL})
		case *tg.MessageEntitySpoiler:
			out.Entities = append(out.Entities, TGEntity{Type: "spoiler", Offset: x.Offset, Length: x.Length})
		}
	}
	if rm, ok := m.ReplyMarkup.(*tg.ReplyInlineMarkup); ok {
		for _, row := range rm.Rows {
			for _, b := range row.Buttons {
				if tu, ok := b.Type.(*tg.InlineButtonTypeURL); ok && tu.URL != "" {
					out.Buttons = append(out.Buttons, tu.URL)
				}
			}
		}
	}
	if mp, ok := m.Media.(*tg.MessageMediaPhoto); ok {
		out.MediaSpoiler = mp.Spoiler
		if ph, ok := mp.Photo.(*tg.Photo); ok {
			out.Photo = &TGPhoto{ID: ph.ID, AccessHash: ph.AccessHash, FileReference: ph.FileReference, DCID: ph.DCID}
		}
	}
	return out
}

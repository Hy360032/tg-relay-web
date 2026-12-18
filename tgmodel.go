package main

import "context"

// TGEntity is the small, rendering-free subset of a Telegram message entity
// that the relay needs: hidden text links and spoiler ranges.
type TGEntity struct {
	Type   string // "text_url" or "spoiler"
	Offset int    // UTF-16 code units
	Length int
	URL    string
}

// TGPhoto identifies a Telegram photo without carrying its bytes around.
type TGPhoto struct {
	ID            int64
	AccessHash    int64
	FileReference []byte
	DCID          int
}

// TGMessage is a transport-neutral view of one Telegram message. The Telegram
// client adapter fills it; the rule engine only reads it.
type TGMessage struct {
	ID           int
	ChatID       int64
	SenderID     int64
	Out          bool
	Text         string
	GroupedID    int64
	Entities     []TGEntity
	Buttons      []string // explicit URL buttons only
	Photo        *TGPhoto
	MediaSpoiler bool
	NoForwards   bool
	Action       bool
}

// TGDialog is the subset of a dialog used for source selection and aliases.
type TGDialog struct {
	ID          int64
	Name        string
	Username    string
	Usernames   []string
	IsChannel   bool
	IsGroup     bool
	Unavailable bool
	NoForwards  bool
	Left        bool
	Deactivated bool
	Deleted     bool
	Kicked      bool
	Pts         int
	AccessHash  int64
}

// TGClient is the personal-account Telegram surface used by the rule engine.
type TGClient interface {
	GetDialogs(ctx context.Context) ([]TGDialog, error)
	ResolveInputUser(ctx context.Context, id int64) (bool, error)
	SendText(ctx context.Context, target int64, text string, spoiler bool) error
	SendPhoto(ctx context.Context, target int64, photo *TGPhoto, caption string, spoiler bool) error
	RuleState() *RuleState
}

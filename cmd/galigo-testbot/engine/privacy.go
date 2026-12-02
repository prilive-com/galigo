package engine

// ChatRef returns how a chat id may appear in reports, labels and logs. Under the Bot API id rule, a positive id is a
// user, or that user's private chat with the bot, so it is a user id and prints as "private". Every other chat
// (groups, supergroups, channels) has a negative id and keeps it as an int64, which JSON writes as a number (B-124).
func ChatRef(id int64) any {
	if id > 0 {
		return "private"
	}
	return id
}

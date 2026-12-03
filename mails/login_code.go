package mails

import "go.laravel.com/mail"

type LoginCode struct {
	Code string
}

func (m LoginCode) Build() mail.Message {
	return mail.Message{
		Subject: "Your pDrive sign-in code",
		Text:    "Your pDrive sign-in code is " + m.Code + ". It expires in 5 minutes. If you did not request it, ignore this message.",
	}
}

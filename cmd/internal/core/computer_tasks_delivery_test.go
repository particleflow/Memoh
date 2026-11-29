package core

import (
	"errors"
	"testing"

	"github.com/felinics/memoh/internal/chat/thread"
	"github.com/felinics/memoh/internal/computertask"
	"github.com/felinics/memoh/internal/toolcontext"
)

func TestComputerTaskDeliveryProject(t *testing.T) {
	binding := toolcontext.ComputerBinding{BotID: "bot", UserID: "user"}
	for _, tc := range []struct {
		name    string
		session thread.Thread
		want    string
		wantErr error
	}{
		{
			name:    "different_bot",
			session: thread.Thread{BotID: "other-bot", CreatedByUserID: "user", WorkdirID: "workspace"},
			wantErr: computertask.ErrDenied,
		},
		{
			name:    "different_user",
			session: thread.Thread{BotID: "bot", CreatedByUserID: "other-user", WorkdirID: "workspace"},
			wantErr: computertask.ErrDenied,
		},
		{
			name:    "bound_workspace",
			session: thread.Thread{BotID: "bot", CreatedByUserID: "user", WorkdirID: "workspace"},
			want:    "workspace",
		},
		{
			name:    "unbound_workspace",
			session: thread.Thread{BotID: "bot", CreatedByUserID: "user"},
			want:    "default",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := computerTaskDeliveryProject(tc.session, binding)
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("computerTaskDeliveryProject() = (%q, %v), want (%q, %v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

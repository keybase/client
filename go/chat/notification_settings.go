package chat

import (
	"context"
	"strconv"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/utils"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
)

func getGlobalAppNotificationSettings(ctx context.Context, g *globals.Context, ri func() chat1.RemoteInterface) (
	res chat1.GlobalAppNotificationSettings, err error,
) {
	settings, err := ri().GetGlobalAppNotificationSettings(ctx)
	if err != nil {
		return res, err
	}
	state, err := g.GregorState.State(ctx)
	if err != nil {
		return res, err
	}
	plaintextDesktopDisabled, err := utils.GetGregorBoolFromState(state,
		utils.DisablePlaintextDesktopGregorKey, false)
	if err != nil {
		return res, err
	}
	settings.Settings[chat1.GlobalAppNotificationSetting_PLAINTEXTDESKTOP] = !plaintextDesktopDisabled

	convertHeic, err := utils.GetGregorBoolFromState(state, utils.ConvertHEICGregorKey, true)
	if err != nil {
		return res, err
	}
	settings.Settings[chat1.GlobalAppNotificationSetting_CONVERTHEIC] = convertHeic
	return settings, nil
}

// setGlobalAppNotificationSettings checks before each write that uid is still
// logged in, unless uid is nil.
func setGlobalAppNotificationSettings(ctx context.Context, g *globals.Context, ri func() chat1.RemoteInterface,
	uid gregor1.UID, strSettings map[string]bool,
) error {
	check := func() error {
		if uid == nil {
			return nil
		}
		return assertStillLoggedInAs(ctx, g, uid)
	}
	var settings chat1.GlobalAppNotificationSettings
	settings.Settings = make(map[chat1.GlobalAppNotificationSetting]bool)
	for k, v := range strSettings {
		key, err := strconv.Atoi(k)
		if err != nil {
			g.Log.CDebugf(ctx, "setGlobalAppNotificationSettings: failed to convert key: %s", err.Error())
			continue
		}
		gkey := chat1.GlobalAppNotificationSetting(key)
		g.Log.CDebugf(ctx, "setGlobalAppNotificationSettings: setting typ: %s enabled: %v",
			chat1.GlobalAppNotificationSettingRevMap[gkey], v)
		switch gkey {
		case chat1.GlobalAppNotificationSetting_PLAINTEXTDESKTOP:
			if err := check(); err != nil {
				return err
			}
			err = utils.SetGregorBool(ctx, g, utils.DisablePlaintextDesktopGregorKey, !v)
			if err != nil {
				return err
			}
		case chat1.GlobalAppNotificationSetting_CONVERTHEIC:
			if err := check(); err != nil {
				return err
			}
			err = utils.SetGregorBool(ctx, g, utils.ConvertHEICGregorKey, v)
			if err != nil {
				return err
			}
		default:
			settings.Settings[gkey] = v
		}
	}
	if len(settings.Settings) == 0 {
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	return ri().SetGlobalAppNotificationSettings(ctx, settings)
}

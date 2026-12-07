# Moving the e2e gates to a fresh smoke account

Do this when the smoke account has bloated (too many devices and per-user-key generations make device-list RPCs time out). The owner creates the new account and signs it in on the Mac's service and in the simulator's app first. The second account, the e2e team and `KB_E2E_TEST_ACCOUNT_PREFIX` carry over. Every account name stays in `~/.config/keybase-e2e/env`; none goes in the repo.

1. As the old smoke account, add the new one as an **owner** of `KB_E2E_TEAM` (`keybase team add-member <team> --user=<new> --role=owner`). This needs the owner's approval.
2. Stop the old `owner` peer (`keybase --home ~/.config/keybase-e2e/homes/owner ctl stop --shutdown`) and move its home out of `homes/`: setup refuses a peer home signed in as another account.
3. Edit the env file only through `setEnvVars` (`tests/e2e/accounts/env.ts`), after a mode-600 backup: set `KB_SMOKE_USER`, and remove `KB_OWNER_PAPERKEY` (it is the old account's). Update any shell-profile export of `KB_SMOKE_USER` too: the environment wins over the file.
4. `keybase login --switch <new>` on the main service, then `yarn test:e2e:accounts:setup` and `yarn test:e2e:accounts:setup --check`.
5. Switch the simulator's app to the new account before the iOS gate.
6. Give the new account what flows expect and a fresh account lacks:
   - a primary email (ask the owner which address; `keybase.1.emails.addEmail`, visibility 0);
   - `/keybase/private/<new>/test.txt` (the visual tour opens it by name; the folder deep-link flow wants a row);
   - a password, set by the owner (`keybase passphrase set`): the lockdown and delete-account checks refuse a passwordless account;
   - a profile (`keybase.1.user.profileEdit` with a name, bio and location): the profile flows read and restore its fields;
   - a self conversation (`keybase chat send <new> "..."`): the block flow scrolls the inbox to it;
   - "convert HEIC to JPEG" off (`chat.1.local.setGlobalAppNotificationSettingsLocal` with `{settings: {'5': false}}`; a fresh account defaults to on, and the attachment flows expect the `.heic` name kept);
   - the fixed-content channels (`E2E_CHANNELS` in `tests/e2e/shared/chat-data.ts`, all but scratch) deleted and reseeded as the new account, with the owner's OK. Joining them instead leaves a "joined" row as the newest message, which breaks the chat-scroll flows. Join only `#e2e-scratch` and `#e2e-kinds`;
   - the closed subteam (`CLOSED_SUBTEAM` in `chat-data.ts`): seeding finds its channel only as the account that created it. With the owner's OK, rename the old one aside (`keybase team rename`, to a name not starting with `e2e`) and let seeding recreate it. If the create posts no first message ("not an explicit member"), add yourself as a writer, `keybase chat send` once, then `keybase team leave`.
7. Check with `ensureChatData()` (`tests/e2e/shared/chat-data.ts`) before starting a gate.

What a fresh account can never have (a Stellar wallet) comes from `KB_LEGACY_USER`, read-only. The first full run on a new account can show one-time restore mismatches (contact settings read `teams: null` until saved once); they pass from the second run on.

# Dependency compatibility changes

Dependencies are stored in `vendor/` and the default Go build uses them.

`muse-protocol-go` is pinned to commit `573014e7fca56a223b58392ff19cca087e0816d0`.
Its `muse/bootstrap.go` has a compatibility change for [upstream issue 1](https://github.com/CoolkHz/muse-protocol-go/issues/1).
After sending the normal VM wake request, a reported `UNKNOWN` state can proceed to the normal authenticated gateway connection. Other non-running states continue waiting.
The gateway still has to accept the connection before any chat can run.

`internal/account/protocol_compat_test.go` verifies that `UNKNOWN` reaches the gateway after wake, that `STOPPED` does not, and that a rejected gateway cannot become a successful chat.

Running `go mod vendor` replaces the vendored files. Reapply this change and run its test before distributing a new build.

`muse/subscription.go` adds a read of Muse's `fetchSubscriptionAction` using the same account session and Fetch Metadata headers as the official settings page. It publishes rotated cookies through the SDK's existing hook and returns the subscription summary for typed parsing in the account manager. This action reads balances and does not purchase or modify a subscription. Its action identifier may need updating when Muse deploys a new frontend build.

The raw `topupBalance` is in service units. The interface displays token amounts from the official `topupRowValueLabel`, preserving its rounding. Weekly percentage and reset time come from `usage.percentUsed` and `usage.resetsAt`. It does not infer a weekly token total, separate referral ledger, or expiration date.

`muse/proto.go` treats assistant messages marked `message_kind=commentary` or `recipient=commentary` as progress when waiting for generated media. A completed progress message can precede the actual video and must not end the turn. The regression test is `muse/media_commentary_test.go` and Build.ps1 runs it explicitly.

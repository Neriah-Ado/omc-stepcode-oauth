# Source note

OMC StepCode OAuth uses the public CLIProxyAPI plugin ABI and the StepCode login, model, chat, and usage contracts implemented by the open-source StepCode client.

The plugin does not include StepCode client code. It implements the wire calls independently in Go so it can run inside CLIProxyAPI:

- Browser login init and poll endpoints under `/api/stdhttp/v1/cli-login`.
- Passport login-state refresh under `/ucenter/passport/step.openapi.ucenter_passport_api.PassportService/RefreshToken`.
- Model discovery from `{profile}/v1/models`.
- Anthropic-compatible Messages requests from `{profile}/v1/messages`.
- Plan usage from `{profile}/v1/usage`.

StepCode, StepFun, CLIProxyAPI, and Oh-My-CPA names and marks belong to their respective owners. This project is not affiliated with or endorsed by them.

API-key-only credentials have no verified refresh contract and require a new browser sign-in when the upstream rejects them. Credentials created by the browser flow retain the login state required for Passport refresh.

Third-party copyright and license notices are reproduced in `THIRD_PARTY_NOTICES.txt` and included in release archives.

The Passport refresh request follows the official StepCode client contract: the `Oasis-Token` cookie joins the access and refresh JWTs with the literal `...` delimiter.

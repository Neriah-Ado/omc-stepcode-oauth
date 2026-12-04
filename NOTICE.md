# Source note

OMC StepCode OAuth uses the public CLIProxyAPI plugin ABI and the StepCode login, model, chat, and usage contracts implemented by the open-source StepCode client.

The plugin does not include StepCode client code. It implements the wire calls independently in Go so it can run inside CLIProxyAPI:

- Browser login init and poll endpoints under `/api/stdhttp/v1/cli-login`.
- Model discovery from `{profile}/v1/models`.
- Anthropic-compatible Messages requests from `{profile}/v1/messages`.
- Plan usage from `{profile}/v1/usage`.

StepCode, StepFun, CLIProxyAPI, and Oh-My-CPA names and marks belong to their respective owners. This project is not affiliated with or endorsed by them.

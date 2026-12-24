# Usage

## Scope

`omc-stepcode-oauth` is a CLIProxyAPI provider plugin. It reuses the API key issued by StepCode's browser login and calls the official Step model endpoints. It does not start a network listener, store credentials outside CPA's auth directory, or bypass account permissions.

## Install

1. Add the plugin to your CPA plugin directory and enable it:

   ```yaml
   plugins:
     enabled: true
     dir: /path/to/plugins
     configs:
       omc-stepcode-oauth:
         enabled: true
   ```

2. Restart CLIProxyAPI if the host reports that a restart is required.
3. Open the `Step Plan` or `Step Plan Oversea` OAuth card and complete browser sign-in.

## Import an existing StepCode login

Copy the `step` object from `~/.stepcode/auth.json` into a CPA auth file with `"type": "stepcode"`, or import the original file through the panel. The plugin accepts both the wrapped StepCode shape and its own `stepcode` credential shape.

The imported credential keeps the profile (`step_plan` or `step_plan_oversea`) so model, chat, and usage requests stay on the same regional endpoint.

Browser-created credentials retain the login state needed to refresh the StepCode session before it expires. API-key-only legacy credentials have no verified refresh contract; if the upstream rejects the key, sign in again from the panel.

## Verify

Request the model list and confirm that Step models are present:

```sh
curl http://127.0.0.1:8317/v1/models \
  -H "Authorization: Bearer $CPA_API_KEY"
```

Send a minimal request:

```sh
curl http://127.0.0.1:8317/v1/chat/completions \
  -H "Authorization: Bearer $CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"step-3.7-flash","messages":[{"role":"user","content":"ping"}],"max_tokens":16}'
```

The plugin executes the upstream Anthropic Messages API at `{profile}/v1/messages`. CLIProxyAPI translates OpenAI-compatible client requests and responses, so existing OpenAI clients continue to work without plugin-specific changes.

Token counting is reported as unsupported because StepCode has no verified counting endpoint. The plugin does not return an estimate that a client could mistake for a billing-accurate value.

## Gifted Step Explore access

Step Explore is the model a gifted entitlement unlocks. An approved account that had no active Step Plan subscription when it was approved receives a gifted 30-day Flash Pro allowance instead.

Two facts make that work here:

- Step Explore only answers the Anthropic Messages protocol; a Chat Completions request to it returns HTTP 400. This plugin therefore sends every model request to `{profile}/v1/messages`, and CLIProxyAPI converts the client protocol on both sides.
- The gifted allowance is not a separate credential. It is drawn from the same account's Step Plan credit pool, so the same `stepcode` API key, the same `/v1/messages` endpoint, and the same model id are used. No extra token, endpoint, or quota-selection header is required.

`step-explore` is advertised only when Step's model list returns it for the authenticated account, so an account without the entitlement never sees a model it cannot call.

Confirm the gifted model is offered:

```sh
curl http://127.0.0.1:8317/v1/models \
  -H "Authorization: Bearer $CPA_API_KEY" | grep step-explore
```

## Quota

The plugin reads `{profile}/v1/usage` with the same credential used for model requests. The panel shows the plan name and every credit bucket Step returns, including subscription, top-up, and gifted buckets, with each bucket's remaining amount, reset time, and expiry.

## Troubleshooting

- **No models**: confirm the OAuth card completed, or import a valid StepCode credential.
- **401**: the StepCode credential was rejected; sign in again from the panel.
- **403**: the account or token is not allowed to perform this operation; check the account permissions and region.
- **Unknown model**: refresh the model list. Non-chat models such as TTS, ASR, and realtime audio are intentionally filtered out.
- **Wrong region**: the credential profile chooses the API host. Re-login with the correct `Step Plan` entry.
- **Plugin does not load**: confirm CLIProxyAPI is v8.1.15+ and the native library matches the host platform.

## Security boundary

The plugin uses CPA's host HTTP transport and never logs authorization headers, tokens, or credential files. Keep CPA auth files private and do not commit them to source control.

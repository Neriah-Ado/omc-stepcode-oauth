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

The plugin normalizes `developer` to `system`, maps `max_completion_tokens` to `max_tokens`, and sends the StepCode client headers expected by the provider.

## Quota

The plugin reads `{profile}/v1/usage` with the same credential used for model requests. The panel shows the plan name and each subscription or top-up credit bucket returned by Step.

## Troubleshooting

- **No models**: confirm the OAuth card completed, or import a valid StepCode credential.
- **401/403**: the StepCode credential was rejected; sign in again from the panel.
- **Unknown model**: refresh the model list. Non-chat models such as TTS, ASR, and realtime audio are intentionally filtered out.
- **Wrong region**: the credential profile chooses the API host. Re-login with the correct `Step Plan` entry.
- **Plugin does not load**: confirm CLIProxyAPI is v8.1.15+ and the native library matches the host platform.

## Security boundary

The plugin uses CPA's host HTTP transport and never logs authorization headers, tokens, or credential files. Keep CPA auth files private and do not commit them to source control.

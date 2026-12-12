# Zto with a personal ChatGPT plan

Zto uses [Sign in with ChatGPT](https://developers.openai.com/siwc/token-sharing-open-source/sign-in).
The local client handles sign-in, refresh and logout. Only use this on a gateway you
control exclusively, for your own Zto requests. Keep authorization headers out of
proxy logs and traces. Never store plan credentials in Bifrost.

Configure the built-in OpenAI provider and enable virtual key enforcement. Issue a
dedicated virtual key with access to the OpenAI models your plan allows. The route
passes the access token to OpenAI and skips Bifrost provider key selection.
Keep the upstream fixed. Avoid routing rules that replace the model or credentials.

1. Set the Zto provider driver to `bifrost-chatgpt` and the base URL to
   `https://<your-host>/zto_chatgpt/v1`.
2. Run `zto auth set bifrost-chatgpt` and enter the virtual key at the prompt.
3. Run `zto auth login chatgpt https://<your-host>/zto_chatgpt/v1` and authorize Zto.
4. Use `zto auth models bifrost-chatgpt` to select an allowed slug as the provider's model.
5. Start a Zto session and check the OpenAI passthrough entry in Bifrost for the
   session, timing and token usage. Billing estimates in Bifrost do not measure
   remaining ChatGPT plan usage. Log out with `zto auth logout chatgpt`.

The mount accepts only `GET /v1/models` and streaming `POST /v1/responses` with
`store: false`. The latter controls OpenAI response storage. Bifrost's own logging
settings still apply to prompts, tool data and responses.

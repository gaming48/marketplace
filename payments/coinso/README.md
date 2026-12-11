# Coinso adapter

Accepts payments through [Coinso](https://coinso.io/): bank cards, SBP, cryptocurrency, P2P transfer methods and Telegram Stars, subject to the methods enabled for the project by Coinso.

Protocol: [PROTOCOL.md](../../PROTOCOL.md). Image: `ghcr.io/getmikan/adapter-coinso`. Currency: RUB.

## Settings

| key | | where |
|---|---|---|
| `project_id` | | Coinso dashboard → project settings (Merchant/Project ID) |
| `secret_key` | secret | Coinso dashboard → project settings → Secret Key (not the public API Key) |

## Behaviour

- Creates a standard hosted checkout invoice explicitly denominated in RUB, even if the Coinso project's default currency is changed. The payer chooses among the payment methods enabled for the project in Coinso's checkout page. Crypto and Telegram Stars remain payment rails for the RUB-priced invoice; the adapter does not expose Coinso's separate foreign-currency invoice feature because Mikan protocol v1 validates RUB/USD/EUR minor units.
- Checks invoice state with `GET /payment/status?uuid=<invoice_id>`. Coinso's `paid` maps to paid, `expired` and `failed` map to canceled, and `pending` remains pending.
- Verifies `X-Signature` as hex HMAC-SHA256 of the raw webhook body, keyed with the project's Secret Key. Both `payment.success` and `payment.failed` callbacks are forwarded to the panel for an authoritative status lookup.
- Coinso's API does not document an idempotency-key guarantee for invoice creation. A retried create request can therefore create another invoice; the panel tracks only the invoice returned for its stored payment.
- Refunds are not advertised by this adapter.

In Coinso project settings, configure the webhook URL displayed by Mikan. Do not use the public API Key in place of the Secret Key. Coinso test-mode invoices are never credited by this adapter, even when the simulator reports success. Telegram Stars are not available in test mode and, under Telegram's rules, may be used only for digital goods and services.

## Supported methods

The adapter uses Coinso's standard checkout rather than forcing one method. The available methods are determined by the Coinso project configuration and can include cards, SBP, crypto, P2P SBP, P2P card transfers and Telegram Stars. Coinso must enable the relevant methods for the project.

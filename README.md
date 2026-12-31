# Bills

Bills is a standalone Zonapp. Admins give each bill a name, such as **Water bill**
or **Quarterly maintenance**, and select the amount, frequency and recipients.
Frequency options are once, weekly, every two weeks, monthly, quarterly and
yearly. Staff can record payments and customers see their own named bills.

Bills owns its billing schema and records in PostgreSQL. Application Identity
verifies the work
session, checks the current Zonity-scoped team capabilities, and supplies
the active member roster through a private endpoint. The Admin Team flow can run
with that endpoint as its only platform context dependency.

Each schedule bills the recipients selected from the active roster when it was
saved. To add or remove recipients, edit the schedule. Weekly and two-week bills
issue and are due on their scheduled date. Other bills issue at the start of
their billing month and use the selected due day, or the month's last day if
it is shorter. A schedule starting this month creates its first monthly,
quarterly, yearly or one-time bill immediately. All schedules use India time.
Recurring schedules run through the last date or month selected. Issued bills
retain their original name, frequency and payment history when a schedule is edited
or deleted. The app catches up after a restart.

## Try it with the public kit

Install Go 1.26 and Node.js 22 or later. Download
Zonapp Kit 1.0.39 or later and its SHA-256 checksum from the
[Developers page](https://zonity.in/developers/).
Run `shasum -a 256 -c zonapp-kit-v1.tar.gz.sha256` before unpacking it.
For standalone development, export `KIT` with the extracted directory path.
In a maintainer workspace, export `ZON_WS` to use `$ZON_WS/zonapp-kit` by default.
The app's `make test`, `make run`, and `make package` commands call
`build-app.sh` from the selected kit. The script uses the kit's Go SDK directly,
so the next build picks up a refreshed kit. Install the PostgreSQL server tools
(`initdb` and `pg_ctl`) to run `make test`. Tests use disposable private
PostgreSQL instances.

Create a dedicated local development PostgreSQL database. Set
`ZONAPP_DATABASE_DSN` to its connection URL before running the preview. Bills
initializes its tables automatically. With the kit selected, run this from the app root.

```sh
make preview
```

In a maintainer workspace, you can use the kit source directly.

```sh
KIT=../appliance-code/mini-apps/kit make preview
```

Open the printed URLs. Use a regular browser window for the provider and a
private window for the customer. The gateway stores one audience per browser
session. Press Ctrl+C to stop the preview. Reuse the same development database
to preserve records between preview sessions.

1. Click **Sign in as fixture provider**, then **Add bill**.
2. Enter a bill name and amount. Choose **Once**, keep the fixture member
   selected and save the bill with the current start month. Confirm issuance.
3. Click **Sign in as fixture customer** and check the bill.
4. Return to the provider screen and record a payment reference. Refresh the
   customer screen to see the paid status.

## Build and review

Run `make package` with a running Linux Podman engine to build for AMD64.
Use `TARGET_ARCH=arm64` for an ARM64 appliance. The image, descriptor and
OpenAPI files in `release/<architecture>/` form one submission. For asset
names, publishing, and lock updates, follow the
[appliance release guide](https://github.com/zoncaesaradmin/appliance-release/blob/main/docs/developer-guide.md#ship-reviewed-mini-apps-in-a-regular-appliance-release).

## On the appliance

Install a signed release containing Bills. Zon provisions its dedicated database
and Bills initializes the schema on startup.
An Admin signs in through the shared Provider login, selects a Zonity under
**Zonity Admin Team**, and opens **Bills**. Admins configure billing
schedules and choose recipients. Staff can record payments. Open the customer app
with the recipient's phone number to see the bill and its payment status.
**Back to schedules** keeps an unsaved editor draft available when that
schedule is reopened in the same Zonity and page.

During cutover, a candidate with Internal Provider enabled also supports its
existing billing route. That route still uses a linked provider
administrator and enabled offering participation.

- Zonity Admin Team workspace `/provider/office`
- Work mini-app screen `/provider/mini-apps/bills/`
- Customer mini-app screen `/app/mini-apps/bills/`
- [App metadata and API contract](openapi.json)

# Shared tenant websites

Approved: shared deployment; user authorized autonomous execution without further questions.

Tenant administrators create a website from Tenant Panel by name and optional slug. The authenticated management tenant owns the new project. Provision a versioned clean web-template starter (schemas, public-page loader, starter configuration and homepage) inside that project; never copy Acme production data or auth accounts. Existing project creation remains supported.

One Ozmishow deployment resolves tenant-qualified platform addresses such as northwind--store.fastdesign.autoapi.org and verified custom domains through the backend. The backend API root is /api/v1; routing returns current tenant/project slugs plus stable IDs. Shared runtime credentials are explicitly deployment-target scoped; old tenant credentials remain restricted. Shared targets automatically cover newly registered tenants. Existing unqualified addresses may use an explicitly configured legacy tenant. Unknown/inactive/ambiguous ownership fails closed.

Sessions, public data, background invalidation and editing must use full tenant/project scope. Single DNS labels are capped at 63 characters. The starter remains on live publishing until snapshot storage is explicitly configured.

Approaches: a deployment per tenant requires repeated provisioning; shared runtime plus isolated project data reuses existing domain and project APIs and is the approved approach. A bundled clean starter makes automatic creation available without promoting a live customer project to a global template. This is an implementation choice. No deployments, production writes, commits, pushes or unrelated edits.

Review refinements: two-character tenant slugs use t--tenant--project to meet IDNA constraints; existing custom/legacy hosts do not depend on a generated alias fitting 63 characters. Website creation requires live native authority plus a shared runtime credential. The clean starter includes page reordering but does not advertise optional redirect/history transactions until those complete workflows are installed.

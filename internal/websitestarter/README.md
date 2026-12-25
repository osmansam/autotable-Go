# Clean web-template starter

`template.json` is a versioned platform asset, not a dump of a live tenant. The six canonical content schemas and `loadPublicPage` workflow originate in ozmishow-nextjs/docs/autotable/ozmishow; external translation API calls are removed so no source credentials are needed. Native localization endpoints remain available. It includes a minimal project-owned homepage and the section-reordering workflow, with administrator-protected raw data routes and fixed public read workflows. Auth/role schemas are installed separately using the existing project defaults.

`Build` assigns fresh schema IDs and owning tenant/project IDs and replaces only the exact JSON name/slug/time placeholders. Project creation installs these records before clearing `initializing`; any error enters the existing project rollback. The starter uses live publishing, and indexing defaults off until the owner configures and publishes their content.

The starter does not advertise redirect/history/atomic URL-editing capabilities until their complete storage and transactional workflows are installed. This keeps initial page creation available on live publishing.

All active content routes require project admin/superAdmin authentication and authorization. Default website role routes use the same protection; account and role mutations remain behind the platform management boundary. The only anonymous content surfaces are the fixed, read-only published-page and published-site-index workflows. The site index never accepts caller-provided schema/filter inputs and excludes drafts.

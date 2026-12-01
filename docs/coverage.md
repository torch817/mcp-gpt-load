gpt-load-mcp: verified GPT Load release 2.0.0-rc.67, 93 registered routes

ROUTE                                          METHOD PATH                                                       TOOLS
control.access-keys.cost-limits.reset          POST   /access-keys/:id/cost-limits/reset                         gptload_access_key_cost_limits_reset
control.access-keys.create                     POST   /access-keys                                               gptload_access_key_create
control.access-keys.delete                     DELETE /access-keys/:id                                           gptload_access_key_delete
control.access-keys.list                       GET    /access-keys                                               gptload_access_keys_list
control.access-keys.options                    GET    /access-keys/options                                       gptload_access_key_options
control.access-keys.reveal                     POST   /access-keys/:id/reveal                                    gptload_access_key_reveal
control.access-keys.rotate                     POST   /access-keys/:id/rotate                                    gptload_access_key_rotate
control.access-keys.rpm                        GET    /access-keys/:id/rpm                                       gptload_access_key_rpm
control.access-keys.update                     PUT    /access-keys/:id                                           gptload_access_key_update
control.auth.session                           GET    /auth/session                                              gptload_connection_check
control.channels.list                          GET    /channels                                                  gptload_channels_list
control.credential-stages.authorize            POST   /credential-stages/authorizations                          gptload_auth_begin
control.credential-stages.cancel               DELETE /credential-stages/:stage_id                               gptload_stage_cancel
control.credential-stages.device-poll          POST   /credential-stages/:stage_id/device-poll                   gptload_stage_device_poll
control.credential-stages.get                  GET    /credential-stages/:stage_id                               gptload_stage_get
control.credential-stages.import               POST   /credential-stages/import                                  gptload_stage_import
control.credential-stages.import-batch         POST   /credential-stages/import-batch                            gptload_stage_import_batch
control.credential-stages.oauth-callback       POST   /credential-stages/:stage_id/oauth-callback                gptload_stage_oauth_complete
control.group-credentials.batch                POST   /groups/:group_id/credentials/batch                        gptload_credentials_batch
control.group-credentials.connect              POST   /groups/:group_id/credentials/connect                      gptload_credential_connect
control.group-credentials.connect.inspect      POST   /groups/:group_id/credentials/connect/inspect              gptload_credential_connect_inspect
control.group-credentials.delete               DELETE /groups/:group_id/credentials/:credential_id               gptload_credential_delete
control.group-credentials.detail               GET    /groups/:group_id/credentials/:credential_id               gptload_credential_get
control.group-credentials.download             POST   /groups/:group_id/credentials/:credential_id/download      gptload_credential_export
control.group-credentials.download-all         POST   /groups/:group_id/credentials/download-all                 gptload_credentials_export_all
control.group-credentials.import               POST   /groups/:group_id/credentials/import                       gptload_credentials_import
control.group-credentials.list                 GET    /groups/:group_id/credentials                              gptload_credentials_list
control.group-credentials.observation-refresh  POST   /groups/:group_id/credentials/:credential_id/observation-refresh gptload_credential_observation_refresh
control.group-credentials.quota-history        GET    /groups/:group_id/credentials/:credential_id/quota-history gptload_credential_quota_history
control.group-credentials.refresh              POST   /groups/:group_id/credentials/:credential_id/refresh       gptload_credential_refresh
control.group-credentials.reset-credit-consume POST   /groups/:group_id/credentials/:credential_id/reset-credits/consume gptload_credential_reset_credit_consume
control.group-credentials.restore              POST   /groups/:group_id/credentials/:credential_id/restore       gptload_credential_restore
control.group-credentials.reveal               POST   /groups/:group_id/credentials/:credential_id/reveal        gptload_credential_reveal
control.group-credentials.test                 POST   /groups/:group_id/credentials/:credential_id/test          gptload_credential_test
control.group-credentials.test-restore         POST   /groups/:group_id/credentials/:credential_id/test/restore  gptload_credential_test_restore
control.group-credentials.update               PUT    /groups/:group_id/credentials/:credential_id               gptload_credential_update
control.group-models.discover                  POST   /groups/:group_id/models/discover                          gptload_group_models_discover
control.groups.channel.update                  PUT    /groups/:group_id/channel                                  gptload_group_channel_update
control.groups.create                          POST   /groups                                                    gptload_group_create
control.groups.delete                          DELETE /groups/:group_id                                          gptload_group_delete
control.groups.get                             GET    /groups/:group_id                                          gptload_group_get
control.groups.list                            GET    /groups                                                    gptload_groups_list
control.groups.models.get                      GET    /groups/:group_id/models                                   gptload_group_models_get
control.groups.models.update                   PUT    /groups/:group_id/models                                   gptload_group_models_update
control.groups.options                         GET    /groups/options                                            gptload_group_options
control.groups.retired-update                  PUT    /groups/:group_id                                          internal-only: retired in rc.67: the route is registered but always returns 404; the supported mutations are groups.settings.update / groups.channel.update / groups.models.update
control.groups.settings.get                    GET    /groups/:group_id/settings                                 gptload_group_settings_get
control.groups.settings.update                 PUT    /groups/:group_id/settings                                 gptload_group_settings_update
control.health                                 GET    /health                                                    gptload_health
control.home                                   GET    /home                                                      gptload_home_dashboard
control.home.statistics                        GET    /home/statistics                                           gptload_home_statistics
control.home.subscription-accounts             GET    /home/subscription-accounts                                gptload_subscription_accounts
control.logs.get                               GET    /logs/:request_id                                          gptload_log_get
control.logs.list                              GET    /logs                                                      gptload_logs_list
control.model-prices.batch                     POST   /model-prices/batch                                        gptload_model_price_batch
control.model-prices.delete                    DELETE /model-prices/:id                                          gptload_model_price_delete
control.model-prices.detail                    GET    /model-prices/:id                                          gptload_model_price_get
control.model-prices.list                      GET    /model-prices                                              gptload_model_prices_list
control.model-prices.reset                     POST   /model-prices/:id/reset                                    gptload_model_price_reset
control.model-prices.sources                   GET    /model-prices/sources                                      gptload_model_price_sources
control.model-prices.sync                      POST   /model-prices/sync                                         gptload_model_price_sync
control.model-prices.update                    PUT    /model-prices/:id                                          gptload_model_price_update
control.models.client-catalog.get              GET    /models/client-catalog                                     gptload_client_catalog_get
control.models.client-catalog.preview          POST   /models/client-catalog/preview                             gptload_client_catalog_preview
control.models.client-catalog.update           PUT    /models/client-catalog                                     gptload_client_catalog_update
control.models.discover                        POST   /models/discover                                           gptload_models_discover
control.models.list                            GET    /models                                                    gptload_models_list
control.models.profile.get                     GET    /models/profile                                            gptload_model_profile_get
control.models.profile.update                  PUT    /models/profile                                            gptload_model_profile_update
control.modern.access-keys                     GET    /modern/access-keys                                        internal-only: modern UI projection superseded by control.access-keys.list; kept in the registry for drift audit only
control.modern.credentials.get                 GET    /modern/groups/:group_id/credentials/:credential_id        internal-only: modern credential detail duplicates control.group-credentials.detail; canonical tool uses the classic contract
control.modern.credentials.list                GET    /modern/groups/:group_id/credentials                       internal-only: modern credential collection duplicates control.group-credentials.list with UI sort filters; canonical tool uses the classic contract
control.modern.credentials.options             GET    /modern/credentials/options                                gptload_credential_options
control.modern.credentials.rpm                 GET    /modern/groups/:group_id/credentials/:credential_id/rpm    gptload_credential_rpm
control.modern.groups                          GET    /modern/groups                                             internal-only: modern UI projection superseded by control.groups.list; kept in the registry for drift audit only
control.modern.groups.usage                    GET    /modern/groups/usage                                       internal-only: modern UI projection of per-group usage; control.usage + gptload_usage_summary cover the same data
control.proxies.batch                          POST   /proxies/batch                                             gptload_proxy_batch
control.proxies.create                         POST   /proxies                                                   gptload_proxy_create
control.proxies.impact                         POST   /proxies/impact                                            gptload_proxy_impact
control.proxies.import                         POST   /proxies/import                                            gptload_proxy_import
control.proxies.list                           GET    /proxies                                                   gptload_proxies_list
control.proxies.reveal                         POST   /proxies/:id/reveal                                        gptload_proxy_reveal
control.proxies.test                           POST   /proxies/:id/test                                          gptload_proxy_test
control.proxies.test-url                       PUT    /proxies/test-url                                          gptload_proxy_test_url_update
control.proxies.update                         PUT    /proxies/:id                                               gptload_proxy_update
control.route.inspect                          POST   /route/inspect                                             gptload_route_inspect, gptload_route_matrix, gptload_change_impact
control.settings.get                           GET    /settings                                                  gptload_settings_get
control.settings.request-redaction.preview     POST   /settings/request-redaction/preview                        gptload_redaction_preview
control.settings.request-redaction.validate    POST   /settings/request-redaction/validate                       gptload_redaction_validate
control.settings.update                        PUT    /settings                                                  gptload_settings_update
control.system.info                            GET    /system/info                                               gptload_system_info
control.system.update                          GET    /system/update                                             gptload_update_check
control.usage                                  GET    /usage                                                     gptload_usage_summary, gptload_usage_compare, gptload_usage_report

115 tool names promised by the registry
coverage: every registered route is bound to a tool or has an explicit internal-only reason

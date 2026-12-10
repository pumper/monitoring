#!/bin/sh
# Renders alertmanager.yml from the template using env vars (no secrets in env).
set -eu
sed -e "s|\${ALERT_SMTP_HOST}|${ALERT_SMTP_HOST}|g" -e "s|\${ALERT_EMAIL_FROM}|${ALERT_EMAIL_FROM}|g" \
    -e "s|\${ALERT_SMTP_USER}|${ALERT_SMTP_USER}|g" -e "s|\${ALERT_EMAIL_TO}|${ALERT_EMAIL_TO}|g" \
    /etc/alertmanager/alertmanager.yml.tmpl > /tmp/alertmanager.yml
exec /bin/alertmanager --config.file=/tmp/alertmanager.yml --storage.path=/alertmanager --web.external-url=http://alertmanager:9093

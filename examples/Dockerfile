ARG INIT_IMAGE=ghcr.io/fmotalleb/the-one:latest
FROM ${INIT_IMAGE} AS init
FROM nginx:latest
COPY --from=init /the-one /the-one
COPY config.yaml /config.yaml
STOPSIGNAL SIGTERM
ENTRYPOINT ["/the-one"]
CMD ["-c", "/config.yaml"]

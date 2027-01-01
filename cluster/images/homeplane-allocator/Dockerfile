FROM gcr.io/distroless/static:nonroot

ARG TARGETOS
ARG TARGETARCH

ADD bin/${TARGETOS}_${TARGETARCH}/allocator /usr/local/bin/homeplane-allocator

USER 65532
ENTRYPOINT ["homeplane-allocator"]

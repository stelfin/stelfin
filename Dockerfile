# Single static binary, small container, no node_modules — matching the ops
# posture documented in docs/architecture.md. Nothing in the runtime image can
# be "logged into" or shelled into for debugging on purpose: a payments server
# should be trivial to audit and hard to tamper with from inside its own
# container.

FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src

# Dependencies first so they cache across builds that only touch source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/stelfind ./cmd/stelfind

# distroless "static" carries CA certificates (Horizon, the Anthropic API and
# the chat platform APIs are all called over HTTPS) and a built-in non-root user,
# nothing else — no shell, no package manager, no attack surface beyond the
# binary itself.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/stelfind /stelfind

USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/stelfind"]

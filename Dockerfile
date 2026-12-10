FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY src ./src
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /nightwatch ./src

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /nightwatch /nightwatch
ENV PORT=8000
EXPOSE 8000
USER nonroot:nonroot
ENTRYPOINT ["/nightwatch"]

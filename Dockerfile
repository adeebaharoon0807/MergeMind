FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir /out && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

FROM gcr.io/distroless/static-debian12:nonroot
# Configuration must come from the environment, never from a .env file.
ENV APP_ENV=production
COPY --from=build /out/ /app/
EXPOSE 9090
# One image for all roles: override with /app/worker or /app/migrate.
CMD ["/app/api"]

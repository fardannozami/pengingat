FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /pengingat ./cmd/pengingat

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /pengingat /pengingat
EXPOSE 8090
ENTRYPOINT ["/pengingat"]

# HW 1a — RESTful API with Go and Gin

A single-node HTTP server exposing a small albums API.

## Endpoints

| Method | Path | Description |
|---|---|---|
| GET | /albums | Return all albums as JSON |
| POST | /albums | Add an album from the JSON request body |
| GET | /albums/:id | Return one album, or 404 |

## Running locally

    go run .

Listens on :8080.

## Example requests

    curl http://localhost:8080/albums
    curl http://localhost:8080/albums/2

    curl -i -X POST http://localhost:8080/albums \
      -H "Content-Type: application/json" \
      -d '{"id":"4","title":"Kind of Blue","artist":"Miles Davis","price":52.99}'

## Running on GCP

Deployed to Google Cloud Shell and exposed via Web Preview on port 8080.
(screenshots below / in screenshots/)

Note: the server binds to `:8080` rather than `localhost:8080`. Binding to
localhost restricts the listener to the loopback interface, so requests from
outside the machine are never seen by the process. The empty host binds to all
interfaces.

## Known limitations

- Data is stored in a package-level slice, so all state is lost on restart.
- `albums` is read and written from handlers without synchronization. Gin
  serves each request in its own goroutine, so concurrent POSTs are a data
  race. A mutex would be needed for correctness.
- No validation: a POST with missing fields succeeds and stores zero values,
  since BindJSON only overwrites fields present in the JSON.
- Price is a float64, which is the wrong type for money.



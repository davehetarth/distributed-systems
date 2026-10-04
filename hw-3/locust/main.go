package main

import (
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

type album struct {
	ID     string  `json:"id"`
	Title  string  `json:"title"`
	Artist string  `json:"artist"`
	Price  float64 `json:"price"`
}


var (
	mu     sync.RWMutex
	albums = map[string]album{
		"1": {ID: "1", Title: "Blue Train", Artist: "John Coltrane", Price: 56.99},
		"2": {ID: "2", Title: "Jeru", Artist: "Gerry Mulligan", Price: 17.99},
		"3": {ID: "3", Title: "Sarah Vaughan and Clifford Brown", Artist: "Sarah Vaughan", Price: 39.99},
	}
)

func main() {
	router := gin.Default()
	router.GET("/albums", getAlbums)
	router.GET("/albums/:id", getAlbumByID)
	router.POST("/albums", postAlbums)

	router.Run(":8080")
}

// getAlbums responds with the list of all albums as JSON.
func getAlbums(c *gin.Context) {
	// Copy under the read lock, then release before serializing.
	// JSON marshalling is the expensive part; holding the lock
	// across it would block every other request for its duration.
	mu.RLock()
	out := make([]album, 0, len(albums))
	for _, a := range albums {
		out = append(out, a)
	}
	mu.RUnlock()

	c.IndentedJSON(http.StatusOK, out)
}

// postAlbums adds an album from JSON received in the request body.
func postAlbums(c *gin.Context) {
	var newAlbum album

	if err := c.BindJSON(&newAlbum); err != nil {
		return
	}

	mu.Lock()
	albums[newAlbum.ID] = newAlbum
	mu.Unlock()

	c.IndentedJSON(http.StatusCreated, newAlbum)
}

// getAlbumByID returns the album whose ID matches the id path parameter.
func getAlbumByID(c *gin.Context) {
	id := c.Param("id")

	mu.RLock()
	a, ok := albums[id]
	mu.RUnlock()

	if ok {
		c.IndentedJSON(http.StatusOK, a)
		return
	}
	c.IndentedJSON(http.StatusNotFound, gin.H{"message": "album not found"})
}
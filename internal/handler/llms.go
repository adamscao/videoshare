package handler

import (
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/adamscao/videoshare/internal/models"
	"github.com/gin-gonic/gin"
)

// ServeLLMsTxt serves web/llms.txt, the upload instructions for AI agents and
// scripts, with the site's own address and the current tag limits filled in.
func ServeLLMsTxt(c *gin.Context) {
	text, err := os.ReadFile("web/llms.txt")
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-cache")
	c.String(http.StatusOK, "%s", strings.NewReplacer(
		"{{baseURL}}", baseURL(c),
		"{{maxTags}}", strconv.Itoa(models.MaxTags),
		"{{maxTagLength}}", strconv.Itoa(models.MaxTagLength),
	).Replace(string(text)))
}

package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func GetBanlvRunRefund(c *gin.Context) {
	result, err := service.ProcessBanlvRunRefund(c.GetInt("id"), c.Param("run_id"), false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": "run refund unavailable"})
		return
	}
	c.JSON(http.StatusOK, result)
}

package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/plate-platform/assure-api/api"
	"github.com/plate-platform/assure-api/config"
	"github.com/plate-platform/assure-api/internal/costreporter"
	"github.com/plate-platform/assure-api/internal/startupvalidator"
	"github.com/plate-platform/assure-api/services"
	"github.com/spf13/cobra"
)

var (
	configFile string
	port       int
)

var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the Assure API server",
	Long:  `Start the Assure API server with AI-powered test generation and execution.`,
	Run: func(cmd *cobra.Command, args []string) {
		runServer(cmd)
	},
}

func init() {
	serveCmd.Flags().StringVarP(&configFile, "config", "c", "config.yaml", "Config file path")
	serveCmd.Flags().IntVarP(&port, "port", "p", 0, "Server port (overrides config.yaml)")
}

func runServer(cmd *cobra.Command) {
	// Plan §5.4 / §7.5 startup validation. Fails fast on bad/missing
	// PLATE_ENV, BYOK + PLATE_CUSTOMER_ID mismatch, and customer-facing envs
	// without an explicit customer or PLATE_INTERNAL_DEPLOYMENT flag.
	startupCfg := startupvalidator.ValidateOrExit()

	// Load configuration
	cfg, err := config.LoadConfig(configFile)
	if err != nil {
		fmt.Printf("Warning: Could not load config file %s: %v\n", configFile, err)
		cfg = config.DefaultConfig()
	}

	// Override port only when -p was explicitly passed; otherwise config wins.
	if cmd.Flags().Changed("port") {
		cfg.Server.Port = port
	}

	// Initialize services
	serviceManager := services.NewManager(cfg)

	// Construct the cost reporter only when explicitly configured. AI requests
	// must work in local dev without cost-api running.
	var costReporter *costreporter.Reporter
	if token := os.Getenv("COST_API_S2S_TOKEN"); token != "" {
		costAPIURL := os.Getenv("COST_API_URL")
		if costAPIURL == "" {
			costAPIURL = "http://localhost:8090"
		}
		costReporter = costreporter.New(costreporter.Config{
			CostAPIURL:    costAPIURL,
			S2SToken:      token,
			Environment:   startupCfg.PlateEnv,
			CustomerID:    startupCfg.CustomerID,
			ProviderPayer: startupCfg.ProviderPayer,
		})
		serviceManager.SetCostReporter(costReporter)
		fmt.Printf("Cost reporter configured → %s\n", costAPIURL)
	} else {
		fmt.Println("Cost reporter disabled (COST_API_S2S_TOKEN not set)")
	}

	// Create and configure server
	server := api.NewServer(cfg, serviceManager)

	// Create HTTP server
	addr := fmt.Sprintf(":%d", cfg.Server.Port)
	httpServer := &http.Server{
		Addr:    addr,
		Handler: server.Router(),
	}

	// Graceful shutdown
	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan

		fmt.Println("\nShutting down server...")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if costReporter != nil {
			costReporter.Shutdown(ctx)
		}
		httpServer.Shutdown(ctx)
	}()

	fmt.Printf("Assure Service started on port %d\n", cfg.Server.Port)
	fmt.Printf("API Documentation: http://localhost:%d/docs\n", cfg.Server.Port)
	
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Printf("Server error: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("Server exited")
}

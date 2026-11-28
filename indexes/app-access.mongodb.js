// MongoDB indexes for the test-apps access codes (internal/appaccess).
// ⚠️ Ce fichier ne s'exécute PAS tout seul. Les index réellement posés sont
// déclarés dans internal/indexes/indexes.go et créés au démarrage de l'API ;
// un test refuse tout écart entre les deux.

// ⚠️ LE CODE EST UNIQUE POUR TOUJOURS, révoqués compris : redonner un code
// révoqué à un autre groupe rouvrirait la page à l'ancien.
db.app_access_codes.createIndex({ code: 1 }, { unique: true });

// Les chiffres de la console : par période, puis par code.
db.app_downloads.createIndex({ at: -1 });
db.app_downloads.createIndex({ code_id: 1, at: -1 });
